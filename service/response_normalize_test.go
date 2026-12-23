package service

import (
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/types"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

var chatCompletionIDPattern = regexp.MustCompile(`^chatcmpl-[A-Za-z0-9]{24}$`)

func requireChatCompletionID(t *testing.T, id string) {
	t.Helper()
	require.Regexp(t, chatCompletionIDPattern, id)
	suffix := strings.TrimPrefix(id, "chatcmpl-")
	require.NotContains(t, suffix, "-")
	require.True(t, strings.ContainsAny(suffix, "abcdefghijklmnopqrstuvwxyz"), "missing lowercase: %s", id)
	require.True(t, strings.ContainsAny(suffix, "ABCDEFGHIJKLMNOPQRSTUVWXYZ"), "missing uppercase: %s", id)
	require.True(t, strings.ContainsAny(suffix, "0123456789"), "missing digit: %s", id)
}

func requireJSONNullField(t *testing.T, data, path string) {
	t.Helper()
	value := gjson.Get(data, path)
	require.True(t, value.Exists(), "missing field %s in %s", path, data)
	require.Equal(t, gjson.Null, value.Type, "field %s is not null in %s", path, data)
}

func TestGetGatewayResponseIDFormatAndStability(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	first := GetGatewayResponseID(c)
	requireChatCompletionID(t, first)
	require.Equal(t, first, GetGatewayResponseID(c), "same request must reuse the same id")
	require.Equal(t, first, GetGatewayResponseID(c))

	other := ginJSONContext(t, "/v1/chat/completions", "{}")
	require.NotEqual(t, first, GetGatewayResponseID(other))

	seen := make(map[string]struct{}, 200)
	for i := 0; i < 200; i++ {
		id := GetGatewayResponseID(ginJSONContext(t, "/v1/chat/completions", "{}"))
		requireChatCompletionID(t, id)
		_, duplicate := seen[id]
		require.False(t, duplicate, "duplicate generated id: %s", id)
		seen[id] = struct{}{}
	}
}

func TestGatewayResponseIDSharedWhenContextCopiedBeforeFirstRead(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	installResponseProtocol(c, types.RelayFormatOpenAI)
	copied := c.Copy()

	id := GetGatewayResponseID(copied)
	requireChatCompletionID(t, id)
	assert.Equal(t, id, GetGatewayResponseID(c))
}

func TestGetGatewayResponseIDConcurrentFirstUse(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	var ids [8]string
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range ids {
		wg.Go(func() {
			<-start
			ids[i] = GetGatewayResponseID(c)
		})
	}
	close(start)
	wg.Wait()

	id := GetGatewayResponseID(c)
	requireChatCompletionID(t, id)
	for _, got := range ids {
		assert.Equal(t, id, got)
	}
}

func TestNormalizeNonStreamChatResponseOverridesUpstreamIDAndAddsNulls(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	c.Writer.Header().Set("X-Request-Id", "keep-this-request-id")

	upstream := `{"id":"b54ea1e8-4dad-473d-9519-e12c976339dc","object":"chat.completion","created":1791902120,"model":"glm-5.3","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hello"}}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`
	out := string(RewriteResponseBody(c, []byte(upstream)))

	gatewayID := GetGatewayResponseID(c)
	requireChatCompletionID(t, gatewayID)
	require.Equal(t, gatewayID, gjson.Get(out, "id").String())
	require.NotContains(t, out, "b54ea1e8-4dad-473d-9519-e12c976339dc")
	require.Equal(t, "keep-this-request-id", c.Writer.Header().Get("X-Request-Id"))

	requireJSONNullField(t, out, "service_tier")
	requireJSONNullField(t, out, "system_fingerprint")
	requireJSONNullField(t, out, "choices.0.logprobs")
	requireJSONNullField(t, out, "choices.0.message.refusal")
	require.Equal(t, "hello", gjson.Get(out, "choices.0.message.content").String())

	// Re-normalizing the same body is idempotent and keeps the request id.
	again := string(RewriteResponseBody(c, []byte(out)))
	require.Equal(t, out, again)
	require.Equal(t, gatewayID, gjson.Get(again, "id").String())
}

func TestNormalizeNonStreamChatResponsePreservesExistingStandardValues(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	upstream := `{"id":"legacy","object":"chat.completion","model":"m","service_tier":"default","system_fingerprint":"fp_abc","choices":[{"index":0,"logprobs":{"content":[]},"message":{"role":"assistant","content":"ok","refusal":"blocked"}}]}`
	out := string(RewriteResponseBody(c, []byte(upstream)))

	require.Equal(t, GetGatewayResponseID(c), gjson.Get(out, "id").String())
	require.Equal(t, "default", gjson.Get(out, "service_tier").String())
	require.Equal(t, "fp_abc", gjson.Get(out, "system_fingerprint").String())
	require.True(t, gjson.Get(out, "choices.0.logprobs").IsObject())
	require.Equal(t, "blocked", gjson.Get(out, "choices.0.message.refusal").String())
}

func TestNormalizeStreamChunksShareRequestIDAndEmitNullFields(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	gatewayID := GetGatewayResponseID(c)

	chunks := []string{
		`{"id":"b54ea1e8-4dad-473d-9519-e12c976339dc","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"Hi"}}]}`,
		`{"id":"chatcmpl-upstream","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":" there"}}]}`,
		`{"id":"c3","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`{"id":"c4","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`,
	}
	for i, chunk := range chunks {
		frames, handled := RewriteStreamChunk(c, chunk)
		require.True(t, handled, "chunk %d should be normalized", i)
		require.Len(t, frames, 1)
		out := frames[0].JSON
		require.Equal(t, gatewayID, gjson.Get(out, "id").String(), "chunk %d id", i)
		require.NotContains(t, out, "b54ea1e8-4dad-473d-9519-e12c976339dc")
		require.NotContains(t, out, "chatcmpl-upstream")
		requireJSONNullField(t, out, "service_tier")
		requireJSONNullField(t, out, "system_fingerprint")
		if i < 3 {
			requireJSONNullField(t, out, "choices.0.logprobs")
			requireJSONNullField(t, out, "choices.0.delta.refusal")
		}
	}
}

func TestNormalizeStreamChunkWithoutDeltaStillAddsDeltaRefusal(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	frames, handled := RewriteStreamChunk(c, `{"id":"x","object":"chat.completion.chunk","choices":[{"index":0,"finish_reason":"stop"}]}`)
	require.True(t, handled)
	require.Len(t, frames, 1)
	requireJSONNullField(t, frames[0].JSON, "choices.0.logprobs")
	requireJSONNullField(t, frames[0].JSON, "choices.0.delta.refusal")
}

func TestNormalizeObjectlessOpenAIChunkUsesGatewayIDAndDeltaRefusal(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	installResponseProtocol(c, types.RelayFormatOpenAI)

	frames, handled := RewriteStreamChunk(c, `{"choices":[{"index":0,"finish_reason":"stop"}]}`)
	require.True(t, handled)
	require.Len(t, frames, 1)
	require.Equal(t, GetGatewayResponseID(c), gjson.Get(frames[0].JSON, "id").String())
	requireJSONNullField(t, frames[0].JSON, "service_tier")
	requireJSONNullField(t, frames[0].JSON, "system_fingerprint")
	requireJSONNullField(t, frames[0].JSON, "choices.0.logprobs")
	requireJSONNullField(t, frames[0].JSON, "choices.0.delta.refusal")
}

func TestNormalizeObjectlessUsageOnlyChunkWithoutProtocolMarker(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	frames, handled := RewriteStreamChunk(c, `{"id":"usage-upstream","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`)
	require.True(t, handled)
	require.Len(t, frames, 1)
	require.Equal(t, GetGatewayResponseID(c), gjson.Get(frames[0].JSON, "id").String())
	requireJSONNullField(t, frames[0].JSON, "service_tier")
	requireJSONNullField(t, frames[0].JSON, "system_fingerprint")
	require.EqualValues(t, 3, gjson.Get(frames[0].JSON, "usage.total_tokens").Int())
}

func TestNormalizeSkipsNonChatAndPreservesGatewayResponseID(t *testing.T) {
	for _, format := range []types.RelayFormat{types.RelayFormatOpenAIResponses, types.RelayFormatClaude, types.RelayFormatGemini, types.RelayFormatEmbedding} {
		t.Run(string(format), func(t *testing.T) {
			c := ginJSONContext(t, "/", "{}")
			installResponseProtocol(c, format)
			id := c.GetString(gatewayResponseIDContextKey)
			requireChatCompletionID(t, id)
			chunk := openAIChatChunk("m", "hi")
			got, changed := normalizeOpenAIChatResponse(c, chunk)
			assert.False(t, changed)
			assert.Equal(t, chunk, got)
			assert.Equal(t, id, GetGatewayResponseID(c))
		})
	}
}

func TestNormalizeStreamChunkPreservesOutboundFilters(t *testing.T) {
	c := commandHideThinkingContext(t, constant.ChannelTypeCommand, true)
	installResponseProtocol(c, types.RelayFormatOpenAI)
	c.Set(responseRewriterContextKey, &ResponseRewriter{protocol: types.RelayFormatOpenAI, rewriteModel: true, model: "alias"})
	chunk := `{"object":"chat.completion.chunk","model":"upstream","provider":"private","choices":[{"index":0,"delta":{"content":"hi","reasoning_content":"secret"}}]}`
	want := `{"object":"chat.completion.chunk","model":"alias","choices":[{"index":0,"delta":{"content":"hi","refusal":null},"logprobs":null}],"id":"` + GetGatewayResponseID(c) + `","service_tier":null,"system_fingerprint":null}`
	frames, handled := RewriteStreamChunk(c, chunk)
	require.True(t, handled)
	assert.Equal(t, []ResponseRewriteFrame{{JSON: want}}, frames)
	frames, handled = RewriteStreamChunkImmediate(c, chunk)
	require.True(t, handled)
	assert.Equal(t, []ResponseRewriteFrame{{JSON: want}}, frames)
}

func TestNormalizeSkipsObjectlessLegacyTextCompletion(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	installResponseProtocol(c, types.RelayFormatOpenAI)
	id := c.GetString(gatewayResponseIDContextKey)
	requireChatCompletionID(t, id)
	legacy := `{"id":"cmpl-legacy","choices":[{"index":0,"text":"hi","logprobs":null}]}`
	require.Equal(t, legacy, string(RewriteResponseBody(c, []byte(legacy))))
	frames, handled := RewriteStreamChunk(c, legacy)
	require.False(t, handled)
	require.Empty(t, frames)
	assert.Equal(t, id, GetGatewayResponseID(c))
}

func TestNormalizeSkipsOtherProtocolsAndLegacyCompletions(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	legacy := `{"id":"b54ea1e8-4dad-473d-9519-e12c976339dc","object":"text_completion","choices":[{"index":0,"text":"hi","logprobs":null}]}`
	require.Equal(t, legacy, string(RewriteResponseBody(c, []byte(legacy))))

	responses := `{"type":"response.output_text.delta","delta":"hi","sequence_number":1}`
	require.Equal(t, responses, string(RewriteResponseBody(c, []byte(responses))))

	claude := `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant"}}`
	require.Equal(t, claude, string(RewriteResponseBody(c, []byte(claude))))

	// If the request protocol is explicitly another protocol, leave the payload alone.
	other := ginJSONContext(t, "/v1/responses", "{}")
	installResponseProtocol(other, types.RelayFormatOpenAIResponses)
	body := `{"id":"resp_1","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"x"}}]}`
	require.Equal(t, body, string(RewriteResponseBody(other, []byte(body))))
}
