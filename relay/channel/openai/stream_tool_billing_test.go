package openai

import (
	"testing"

	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOaiStreamHandlerPublishesClaudeToolTokens(t *testing.T) {
	withStreamingTimeout(t)
	const body = `data: {"choices":[{"index":0,"delta":{"role":"assistant"}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"search","arguments":"{\"query\":\"如何统计流式输出的字符数？\"}"}}]}}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":37,"total_tokens":47}}

data: [DONE]

`
	c, recorder, resp, info := newResponsesChatTestContext(t, body, true)
	info.RequestId = t.Name()
	info.RelayMode = relayconstant.RelayModeChatCompletions
	info.UpstreamModelName = "claude-sonnet-4"
	service.RegisterConnection(info, "alice", 10)
	t.Cleanup(func() { service.FinishConnection(info.RequestId) })

	usage, err := OaiStreamHandler(c, info, resp)
	require.Nil(t, err)
	require.NotNil(t, usage)
	assert.Equal(t, 37, usage.CompletionTokens)
	assert.Contains(t, recorder.Body.String(), "如何统计流式输出的字符数？")

	var output *int64
	for _, item := range service.GetConnectionLogSnapshot().Items {
		if item.RequestID == info.RequestId {
			output = item.OutputTokens
			break
		}
	}
	require.NotNil(t, output)
	assert.EqualValues(t, 21+7, *output, "Claude estimate for search and its arguments plus one tool call")
}

func TestOaiStreamHandlerLocalUsageFromChatDeltas(t *testing.T) {
	withStreamingTimeout(t)
	const prefix = `data: {"id":"chatcmpl-upstream","object":"chat.completion.chunk","created":1710000000,"model":"gpt-4o-mini","choices":[{"index":0,"delta":`
	const suffix = `,"finish_reason":null}]}` + "\n\n"
	const body = prefix + `{"content":"The"}` + suffix +
		prefix + `{"content":" next step"}` + suffix +
		prefix + `{"reasoning_content":" 先检查"}` + suffix +
		prefix + `{"reasoning":"输入内容"}` + suffix +
		prefix + `{"content":"     "}` + suffix +
		prefix + `{"content":"result","reasoning_content":"ing 过程","reasoning":"忽略重复别名"}` + suffix +
		prefix + `{"content":"\n\"OK\"\\\u4e2d"}` + suffix +
		`data: {"choices":[{"index":0,"delta":{"content":"结尾"}},{"index":1,"delta":{"reasoning":"补充说明"}}]}` + "\n\ndata: [DONE]\n\n"
	c, recorder, resp, info := newResponsesChatTestContext(t, body, true)
	info.RelayMode = relayconstant.RelayModeChatCompletions
	info.UpstreamModelName = "gpt-4o-mini"
	info.SetEstimatePromptTokens(11)
	service.InstallResponseRewriter(c, info)

	usage, err := OaiStreamHandler(c, info, resp)
	require.Nil(t, err)
	require.NotNil(t, usage)
	const text = "The next step 先检查输入内容     resulting 过程\n\"OK\"\\中结尾补充说明"
	want := service.EstimateTokenByModel(info.UpstreamModelName, text)
	assert.Equal(t, 11, usage.PromptTokens)
	assert.Equal(t, want, usage.CompletionTokens)
	assert.Equal(t, 11+want, usage.TotalTokens)
	frames := parseSSEFrames(recorder.Body.String())
	require.Len(t, frames, 10)
	assert.Equal(t, "     ", gjson.Get(frames[4].Data, "choices.0.delta.content").String())
	assert.Equal(t, "补充说明", gjson.Get(frames[7].Data, "choices.1.delta.reasoning").String())
	assert.EqualValues(t, want, gjson.Get(frames[8].Data, "usage.completion_tokens").Int())
	assert.Equal(t, "[DONE]", frames[9].Data)
}

func TestOaiStreamHandlerToolBillingByChoiceAndIndex(t *testing.T) {
	withStreamingTimeout(t)
	for _, name := range []string{"get_weather", "get_time"} {
		operation_setting.SetToolPriceForTest(name, 1)
		t.Cleanup(func() { operation_setting.DeleteToolPriceForTest(name) })
	}
	const body = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"get_weather","arguments":"{\"q\":"}},{"function":{"name":"get_time","arguments":"{}"}}]}},{"index":1,"delta":{"tool_calls":[{"index":0,"function":{"name":"get_weather","arguments":"{}"}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"x\"}"}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"name":"get_time"}}]}},{"index":1,"delta":{"tool_calls":[{"index":1,"function":{"name":"get_time"}}]}}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}

data: [DONE]

`
	c, _, resp, info := newResponsesChatTestContext(t, body, true)
	info.RelayMode = relayconstant.RelayModeChatCompletions

	usage, err := OaiStreamHandler(c, info, resp)
	require.Nil(t, err)
	require.NotNil(t, usage)
	const text = `get_weather{"q":get_time{}get_weather{}"x"}get_timeget_time`
	assert.Equal(t, service.EstimateTokenByModel(info.UpstreamModelName, text)+2*7, usage.CompletionTokens)
	require.NotNil(t, info.ResponsesUsageInfo)
	tools := info.ResponsesUsageInfo.BuiltInTools
	require.NotNil(t, tools["get_weather"])
	require.NotNil(t, tools["get_time"])
	assert.Equal(t, 2, tools["get_weather"].CallCount)
	assert.Equal(t, 2, tools["get_time"].CallCount)
}

func TestOaiStreamHandlerModeSpecificSoftErrors(t *testing.T) {
	withStreamingTimeout(t)
	operation_setting.SetToolPriceForTest("stream_lookup", 1)
	t.Cleanup(func() { operation_setting.DeleteToolPriceForTest("stream_lookup") })
	const body = `data: {"choices":[{"text":"legacy text","delta":{"content":42}}]}

data: {"choices":[{"text":42,"delta":{"tool_calls":[{"index":0,"function":{"name":"stream_lookup"}}]}}]}

data: {"choices":[{"text":" end","delta":{"content":"继续"}}]}

data: [DONE]

`
	for _, tc := range []struct {
		name          string
		mode          int
		text          string
		extra, errors int
	}{
		{"chat", relayconstant.RelayModeChatCompletions, "stream_lookup继续", 7, 1},
		{"legacy", relayconstant.RelayModeCompletions, "legacy text end", 0, 1},
		{"unknown", relayconstant.RelayModeUnknown, "", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, resp, info := newResponsesChatTestContext(t, body, true)
			info.RelayMode = tc.mode
			usage, err := OaiStreamHandler(c, info, resp)
			require.Nil(t, err)
			require.NotNil(t, usage)
			assert.Equal(t, tc.errors, info.StreamStatus.TotalErrorCount())
			assert.Equal(t, service.EstimateTokenByModel(info.UpstreamModelName, tc.text)+tc.extra, usage.CompletionTokens)
			require.NotNil(t, info.ResponsesUsageInfo)
			tool := info.ResponsesUsageInfo.BuiltInTools["stream_lookup"]
			require.NotNil(t, tool)
			assert.Equal(t, 1, tool.CallCount)
		})
	}
}
