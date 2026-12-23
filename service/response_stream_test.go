package service

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With no rewriter installed both hooks must agree on ownership, payload and event.
func assertStreamFilters(t *testing.T, c *gin.Context, data, want, event string) {
	t.Helper()
	var expected []ResponseRewriteFrame
	if data != want {
		expected = []ResponseRewriteFrame{{JSON: want, Event: event}}
	}
	frames, handled := RewriteStreamChunk(c, data)
	assert.Equal(t, data != want, handled)
	assert.Equal(t, expected, frames)
	frames, handled = RewriteStreamChunkImmediate(c, data)
	assert.Equal(t, data != want, handled)
	assert.Equal(t, expected, frames)
}

func TestStreamFilterEscapedKeys(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	installResponseProtocol(c, types.RelayFormatOpenAI)
	// No plain blacklisted literal can trigger the prefilter in this frame.
	const prefix = `{"object":"chat.completion.chunk","choices":[{"delta":{"content":"\u0070rovider, \"credit\", \\u0063redit"`
	const usage = `"\u0070rompt_tokens":7,"completion\u005ftokens":2,"total_tokens":9`
	data := prefix + `,"\u0070rovider":"private","meta":{"cr\u0065dit":1}},"usage\u005Fsource":"hidden"}],"usage":{"in\u0070ut_tokens":99,` + usage + `},"\u0062illing_usage":null}`
	want := prefix + `,"refusal":null},"logprobs":null}],"usage":{` + usage + `},"id":"` + GetGatewayResponseID(c) + `","service_tier":null,"system_fingerprint":null}`
	assertStreamFilters(t, c, data, want, "")
	assert.Equal(t, want, string(RewriteResponseBody(c, []byte(data))))
	assertStreamFilters(t, c, want, want, "")
}

func TestStreamFilterSpecialPaths(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	installResponseProtocol(c, types.RelayFormatOpenAI)
	suffix := `,"id":"` + GetGatewayResponseID(c) + `","service_tier":null,"system_fingerprint":null}`
	const kept = `"content":"a|b: \u0070rovider, \"credit\"","empty":{}`
	for _, tc := range []struct{ name, data, want string }{
		{"pipe", `{"choices":[],"a|b":{"\u0070rovider":"x"},"\u0063redit":1}`, `{"choices":[]` + suffix},
		{"nested", `{"choices":[{"delta":{` + kept + `,":meta":{"!true":{"a|b.c":{"\u0070rovider":"x"}}}}}],"\u0063redit":1}`, `{"choices":[{"delta":{` + kept + `,"refusal":null},"logprobs":null}]` + suffix},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertStreamFilters(t, c, tc.data, tc.want, "")
			assert.Equal(t, tc.want, string(RewriteResponseBody(c, []byte(tc.data))))
		})
	}
}

func TestStreamFilterProtocolUsage(t *testing.T) {
	const chat = `"prompt_tokens":7,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":3},"completion_tokens_details":{"reasoning_tokens":1}`
	const responses = `"input_tokens":7,"output_tokens":2,"input_tokens_details":{"cached_tokens":3}`
	const cache = `"cache_creation_input_tokens":1,"cache_read_input_tokens":3`
	const mixed = chat + `,` + responses + `,` + cache + `,"usage_semantic":"internal","usage_source":"x","billing_usage":{"credit":2},"claude_cache_creation_5_m_tokens":1,"claude_cache_creation_1_h_tokens":0,"total_tokens":9`
	t.Run("chat", func(t *testing.T) {
		c := ginJSONContext(t, "/v1/chat/completions", "{}")
		installResponseProtocol(c, types.RelayFormatOpenAI)
		const prefix = `{"object":"chat.completion.chunk","choices":[],"usage":{`
		want := prefix + chat + `,"total_tokens":9},"id":"` + GetGatewayResponseID(c) + `","service_tier":null,"system_fingerprint":null}`
		assertStreamFilters(t, c, prefix+mixed+`}}`, want, "")
	})
	t.Run("responses", func(t *testing.T) {
		c := ginJSONContext(t, "/v1/responses", "{}")
		installResponseProtocol(c, types.RelayFormatOpenAIResponses)
		const prefix = `{"type":"response.completed","response":{"object":"response","usage":{`
		const want = prefix + responses + `,"total_tokens":9}}}`
		assertStreamFilters(t, c, prefix+mixed+`}}}`, want, "response.completed")
	})
	t.Run("claude", func(t *testing.T) {
		c := ginJSONContext(t, "/v1/messages", "{}")
		installResponseProtocol(c, types.RelayFormatClaude)
		const prefix = `{"type":"message_start","message":{"usage":{` + cache + `,"input_tokens":7,"output_tokens":2`
		assertStreamFilters(t, c, prefix+`,"pro\u0076ider":"private"}}}`, prefix+`}}}`, "message_start")
	})
}

func TestStreamFilterCommandThinkingAndProtocol(t *testing.T) {
	const data = `{"object":"chat.completion.chunk","choices":[{"delta":{"content":"provider","reasoning":"alt","reasoning_content":"想"}}]}`
	c := commandHideThinkingContext(t, constant.ChannelTypeCommand, true)
	installResponseProtocol(c, types.RelayFormatOpenAI)
	want := `{"object":"chat.completion.chunk","choices":[{"delta":{"content":"provider","refusal":null},"logprobs":null}],"id":"` + GetGatewayResponseID(c) + `","service_tier":null,"system_fingerprint":null}`
	assertStreamFilters(t, c, data, want, "")

	other := ginJSONContext(t, "/v1/messages", "{}")
	installResponseProtocol(other, types.RelayFormatClaude)
	assertStreamFilters(t, other, data, data, "")
}

func TestStreamFilterCommandDuplicateThinking(t *testing.T) {
	c := commandHideThinkingContext(t, constant.ChannelTypeCommand, true)
	installResponseProtocol(c, types.RelayFormatOpenAI)
	const thinking = `,"reasoning":"a","reason\u0069ng":"b","reasoning\u005fcontent":"c","reasoning_content":null,"reasoning_content":"d"`
	for _, tc := range []struct{ object, field string }{
		{"chat.completion.chunk", "delta"},
		{"chat.completion", "message"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			prefix := `{"object":"` + tc.object + `","choices":[{"` + tc.field + `":{"content":"\"reasoning\": keep"`
			data := prefix + thinking + `}}]}`
			want := prefix + `,"refusal":null},"logprobs":null}],"id":"` + GetGatewayResponseID(c) + `","service_tier":null,"system_fingerprint":null}`
			assertStreamFilters(t, c, data, want, "")
			assert.Equal(t, want, string(RewriteResponseBody(c, []byte(data))))
		})
	}
}

func TestStreamFilterDuplicateChatID(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	installResponseProtocol(c, types.RelayFormatOpenAI)
	id := GetGatewayResponseID(c)
	const choices = `"choices":[{"message":{"tool_calls":[{"id":"call_1"}],"refusal":null},"logprobs":null}],"service_tier":null,"system_fingerprint":null`
	prefix := `{"id":"` + id + `",` + choices
	for _, tc := range []struct{ name, data, want string }{
		{"plain", `{"choices":[],"id":"a","id":"b"}`, `{"choices":[],"id":"` + id + `","id":"` + id + `","service_tier":null,"system_fingerprint":null}`},
		{"correct first", prefix + `,"i\u0064":"wrong"}`, prefix + `,"i\u0064":"` + id + `"}`},
		{"escaped", `{` + choices + `,"\u0069d":null,"\u0069\u0064":"wrong"}`, `{` + choices + `,"\u0069d":"` + id + `","\u0069\u0064":"` + id + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertStreamFilters(t, c, tc.data, tc.want, "")
			body := RewriteResponseBody(c, []byte(tc.data))
			assert.Equal(t, tc.want, string(body))
			var client map[string]any
			require.NoError(t, common.Unmarshal(body, &client))
			assert.Equal(t, id, client["id"])
			assertStreamFilters(t, c, tc.want, tc.want, "")
		})
	}
}

func TestStreamFilterToolAndMultipleChoices(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	installResponseProtocol(c, types.RelayFormatOpenAI)
	const prefix = `{"object":"chat.completion.chunk","choices":[{"delta":{"tool_calls":[{"function":{"name":"f","arguments":"{\"provider\":1}"`
	data := prefix + `,"provider":"p"}}]}},{"delta":{"content":"a\nb","credit":1}}],"usage":{"input_tokens":1,"prompt_tokens":2}}`
	want := prefix + `}}],"refusal":null},"logprobs":null},{"delta":{"content":"a\nb","refusal":null},"logprobs":null}],"usage":{"prompt_tokens":2},"id":"` + GetGatewayResponseID(c) + `","service_tier":null,"system_fingerprint":null}`
	assertStreamFilters(t, c, data, want, "")
}

func TestChatImmediateAndBufferedRewrite(t *testing.T) {
	withResponseRewriteSetting(t, true, nil, true, []operation_setting.ResponseRewriteRule{rewriteRule("r", nil, "SECRET", "ok")})
	c := newResponseRewriteContext(t, types.RelayFormatOpenAI, "alias", "real")
	prefix := `{"id":"` + GetGatewayResponseID(c) + `","object":"chat.completion.chunk","model":"alias","choices":[{"index":0,"delta":{"content":"`
	const suffix = `","refusal":null},"logprobs":null}],"service_tier":null,"system_fingerprint":null}`
	for _, tc := range []struct {
		rewrite    func(*gin.Context, string) ([]ResponseRewriteFrame, bool)
		data, want string
	}{
		{RewriteStreamChunkImmediate, openAIChatChunk("real", "SE"), prefix + "SE" + suffix},
		{RewriteStreamChunk, openAIChatChunk("real", "SEC"), prefix + suffix},
		{RewriteStreamChunk, openAIChatChunk("real", "invalid") + `{}`, ""},
		{RewriteStreamChunkImmediate, `{"object":"chat.completion.chunk","choices":[{"delta":{}}],}`, ""},
		{RewriteStreamChunk, `{"id":"c1","object":"chat.completion.chunk","model":"real","choices":[{"index":0,"delta":{"content":"RET","meta":{"credit":1,"usage_source":"x"}}}]}`, prefix + suffix},
	} {
		frames, handled := tc.rewrite(c, tc.data)
		require.Equal(t, tc.want != "", handled)
		if !handled {
			assert.Nil(t, frames)
			continue
		}
		assert.Equal(t, []ResponseRewriteFrame{{JSON: tc.want}}, frames)
	}
	assert.Equal(t, []ResponseRewriteFrame{{JSON: prefix + "ok" + suffix}}, FlushResponseRewrite(c))
}
