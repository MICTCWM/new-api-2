package relay

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Return a retryable upstream error so the same request can run on another channel.
type chatTestTransport func(*http.Request)

func (capture chatTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	capture(req)
	return &http.Response{
		StatusCode: http.StatusBadGateway,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"retry"}}`)),
		Request:    req,
	}, nil
}

func chatTestRequest(t testing.TB, raw []byte, capture chatTestTransport) (*gin.Context, *relaycommon.RelayInfo) {
	t.Helper()
	client, err := service.GetHttpClientWithProxySettings("", dto.ChannelSettings{})
	require.NoError(t, err)
	old := client.Transport
	client.Transport = capture
	t.Cleanup(func() { client.Transport = old })
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
	c.Request.Header.Set("Content-Type", "application/json")
	t.Cleanup(func() { common.CleanupBodyStorage(c) })
	request, err := helper.GetAndValidateTextRequest(c, relayconstant.RelayModeChatCompletions)
	require.NoError(t, err)
	common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeOpenAI)
	common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, "http://chat.invalid")
	common.SetContextKey(c, constant.ContextKeyOriginalModel, request.Model)
	return c, relaycommon.GenRelayInfoOpenAI(c, request)
}

func TestTextHelperRetryIsolatesChatAndReplaysOriginal(t *testing.T) {
	raw := []byte(`{
		"model":"client","stream":false,"temperature":0,"top_p":0,"max_tokens":7,"parallel_tool_calls":false,
		"service_tier":"priority","safety_identifier":"private","web_search_options":{"search_context_size":"high"},
		"messages":[{"role":"system","content":"original","name":"author"},{"role":"user","content":"question"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"1","type":"function","function":{"name":"lookup","arguments":"{}"}}]}],
		"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],"extra_client_key":true
	}`)
	var body []byte
	c, info := chatTestRequest(t, raw, func(r *http.Request) {
		var err error
		body, err = io.ReadAll(r.Body)
		require.NoError(t, err)
		require.EqualValues(t, len(body), r.ContentLength)
		require.NotNil(t, r.GetBody)
		replay, err := r.GetBody()
		require.NoError(t, err)
		defer replay.Close()
		got, err := io.ReadAll(replay)
		require.NoError(t, err)
		assert.Equal(t, body, got)
	})
	original, err := common.Marshal(info.Request)
	require.NoError(t, err)
	info.OriginModelName = "route"
	common.SetContextKey(c, constant.ContextKeyOriginalModel, "route")
	c.Set("model_mapping", `{"route":"gpt-5"}`)
	common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{SystemPrompt: "prefix", SystemPromptOverride: true})
	common.SetContextKey(c, constant.ContextKeyChannelParamOverride, map[string]any{"seed": 42})
	apiErr := TextHelper(c, info)
	require.NotNil(t, apiErr)
	require.Equal(t, http.StatusBadGateway, apiErr.StatusCode, apiErr)
	assert.Equal(t, "high", c.GetString("chat_completion_web_search_context_size"))
	assert.True(t, common.GetContextKeyBool(c, constant.ContextKeySystemPromptOverride))
	assert.JSONEq(t, `{
		"model":"gpt-5","stream":false,"max_completion_tokens":7,"parallel_tool_calls":false,"seed":42,
		"web_search_options":{"search_context_size":"high"},
		"messages":[{"role":"developer","content":"prefix\noriginal"},{"role":"user","content":"question"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"1","type":"function","function":{"name":"lookup","arguments":"{}"}}]}],
		"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]
	}`, string(body))

	c.Set("model_mapping", `{"route":"gpt-4o"}`)
	common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{})
	common.SetContextKey(c, constant.ContextKeyChannelParamOverride, map[string]any{})
	apiErr = TextHelper(c, info)
	require.NotNil(t, apiErr)
	require.Equal(t, http.StatusBadGateway, apiErr.StatusCode, apiErr)
	var retry dto.GeneralOpenAIRequest
	require.NoError(t, common.Unmarshal(body, &retry))
	assert.Equal(t, "gpt-4o", retry.Model)
	assert.Equal(t, dto.Message{Role: "system", Content: "original"}, retry.Messages[0])
	require.NotNil(t, retry.Temperature)
	require.NotNil(t, retry.TopP)
	assert.Zero(t, *retry.Temperature)
	assert.Zero(t, *retry.TopP)

	common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{PassThroughBodyEnabled: true})
	apiErr = TextHelper(c, info)
	require.NotNil(t, apiErr)
	require.Equal(t, http.StatusBadGateway, apiErr.StatusCode, apiErr)
	assert.Equal(t, raw, body)
	after, err := common.Marshal(info.Request)
	require.NoError(t, err)
	assert.Equal(t, original, after)
}

func TestTextHelperStreamOptionsAreAttemptLocal(t *testing.T) {
	old := constant.ForceStreamOption
	constant.ForceStreamOption = true
	t.Cleanup(func() { constant.ForceStreamOption = old })
	for _, tc := range []struct {
		name                      string
		stream, fake, passthrough bool
	}{
		{"stream", true, false, false},
		{"nonstream", false, false, false},
		{"fake", false, true, false},
		{"fake passthrough", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`{"model":"gpt-4o","stream":false,"stream_options":{"include_usage":false},"messages":[{"role":"user","content":"hi"}]}`)
			if tc.stream {
				raw = bytes.Replace(raw, []byte(`"stream":false`), []byte(`"stream":true`), 1)
			}
			var sent dto.GeneralOpenAIRequest
			c, info := chatTestRequest(t, raw, func(r *http.Request) {
				require.NoError(t, common.DecodeJson(r.Body, &sent))
			})
			common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, dto.ChannelOtherSettings{FakeNonStreamEnabled: tc.fake})
			common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{PassThroughBodyEnabled: tc.passthrough})
			apiErr := TextHelper(c, info)
			require.NotNil(t, apiErr)
			require.Equal(t, http.StatusBadGateway, apiErr.StatusCode, apiErr)
			assert.False(t, info.ShouldIncludeUsage)
			assert.Equal(t, tc.fake, info.FakeNonStream)
			require.NotNil(t, sent.Stream)
			assert.Equal(t, tc.stream || tc.fake, *sent.Stream)
			if tc.stream || tc.fake {
				require.NotNil(t, sent.StreamOptions)
				assert.True(t, sent.StreamOptions.IncludeUsage)
			} else {
				assert.Nil(t, sent.StreamOptions)
			}
			original := info.Request.(*dto.GeneralOpenAIRequest)
			assert.Equal(t, tc.stream, *original.Stream)
			require.NotNil(t, original.StreamOptions)
			assert.False(t, original.StreamOptions.IncludeUsage)
		})
	}
}

func TestTextHelperVideoValidationBeforePassThrough(t *testing.T) {
	raw := []byte(`{"model":"test","messages":[{"role":"user","content":[{"type":"video_url"}]}]}`)
	c, info := chatTestRequest(t, raw, func(*http.Request) { require.FailNow(t, "invalid video should not reach upstream") })
	common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{PassThroughBodyEnabled: true})
	common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, dto.ChannelOtherSettings{VideoFrameExtractionEnabled: true})
	apiErr := TextHelper(c, info)
	require.NotNil(t, apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	assert.ErrorContains(t, apiErr, "input_video requires")
	after, err := common.Marshal(info.Request)
	require.NoError(t, err)
	assert.JSONEq(t, string(raw), string(after))
}

func BenchmarkTextHelper720K(b *testing.B) {
	msg := `{"role":"user","content":"` + strings.Repeat(" hello", 990) + `"},`
	prefix := `{"model":"gpt-4o","messages":[` + strings.Repeat(msg, 119) + `{"role":"user","content":"`
	const suffix = `"}]}`
	raw := []byte(prefix + strings.Repeat("a", 720000-len(prefix)-len(suffix)) + suffix)
	require.Len(b, raw, 720000)
	for _, tc := range []struct {
		name        string
		passThrough bool
	}{{"regular", false}, {"passthrough", true}} {
		b.Run(tc.name, func(b *testing.B) {
			var sent int64
			c, info := chatTestRequest(b, raw, func(r *http.Request) {
				sent, _ = io.Copy(io.Discard, r.Body)
			})
			common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{PassThroughBodyEnabled: tc.passThrough})
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			var apiErr *types.NewAPIError
			for b.Loop() {
				apiErr = TextHelper(c, info)
			}
			require.NotNil(b, apiErr)
			require.Equal(b, http.StatusBadGateway, apiErr.StatusCode, apiErr)
			require.EqualValues(b, len(raw), sent)
		})
	}
}
