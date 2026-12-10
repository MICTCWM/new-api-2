// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package openai

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/types"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const fastFirstTokenRoleFrame = `data: {"id":"chatcmpl-upstream","object":"chat.completion.chunk","created":1796870074,"model":"deepseek-v4.1-flash-1017","choices":[{"index":0,"delta":{"reasoning_content":"","content":"","role":"assistant"}}]}`

const fastFirstTokenReasoningFrame = `data: {"id":"chatcmpl-upstream","object":"chat.completion.chunk","created":1796870074,"model":"deepseek-v4.1-flash-1017","choices":[{"index":0,"delta":{"reasoning_content":"我们需要","content":""}}]}`

func newFastFirstTokenChatInfo(startTime time.Time) *relaycommon.RelayInfo {
	info := &relaycommon.RelayInfo{
		ChannelMeta: &relaycommon.ChannelMeta{
			UpstreamModelName: "deepseek-v4.1-flash",
		},
		StartTime:       startTime,
		IsStream:        true,
		RelayMode:       relayconstant.RelayModeChatCompletions,
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "deepseek-v4.1-flash",
		DisablePing:     true,
	}
	info.ChannelOtherSettings.FastFirstTokenEnabled = true
	return info
}

func newFastFirstTokenStreamContext(t *testing.T, info *relaycommon.RelayInfo, body io.ReadCloser) (*gin.Context, *httptest.ResponseRecorder, *http.Response) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Set(common.RequestIdKey, "fast-first-token-test")
	oldStreamingTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 300
	t.Cleanup(func() { constant.StreamingTimeout = oldStreamingTimeout })

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       body,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
	}
	return c, recorder, resp
}

func TestFastFirstTokenInjectedBeforeRealReasoning(t *testing.T) {
	// StartTime 回拨，使注入时间点已经过去：占位帧应在真实首字之前立即写出。
	info := newFastFirstTokenChatInfo(time.Now().Add(-2 * time.Second))

	reader, writer := io.Pipe()
	c, recorder, resp := newFastFirstTokenStreamContext(t, info, reader)

	go func() {
		defer writer.Close()
		_, _ = writer.Write([]byte(fastFirstTokenRoleFrame + "\n\n"))
		// 留出足够时间让 scanner 读到 role 帧、调度 goroutine 完成注入。
		time.Sleep(50 * time.Millisecond)
		_, _ = writer.Write([]byte(fastFirstTokenReasoningFrame + "\n\n"))
		_, _ = writer.Write([]byte("data: [DONE]\n\n"))
	}()

	usage, apiErr := OaiStreamHandler(c, info, resp)
	require.Nil(t, apiErr)
	require.NotNil(t, usage)

	state := info.FastFirstToken
	require.NotNil(t, state)
	require.True(t, state.Emitted(), "占位词应已写出")

	body := recorder.Body.String()
	frames := openaiPlanDataFrames(body)
	require.GreaterOrEqual(t, len(frames), 3)

	// 第一帧必须是思考占位帧：只带思考词，不带正文。
	first := frames[0]
	require.True(t, gjson.Valid(first), "第一帧必须是合法 JSON: %s", first)
	require.Equal(t, "assistant", gjson.Get(first, "choices.0.delta.role").String())
	require.Equal(t, "", gjson.Get(first, "choices.0.delta.content").String())
	require.Equal(t, state.Word()+" ", gjson.Get(first, "choices.0.delta.reasoning_content").String())
	require.True(t, gjson.Get(first, "object").String() == "chat.completion.chunk")
	// model 优先复用已观测到的上游首帧，观测不到时回落到客户端请求名；两者都合法。
	require.NotEmpty(t, gjson.Get(first, "model").String())
	require.Equal(t, gjson.Null, gjson.Get(first, "choices.0.finish_reason").Type, "占位帧的 finish_reason 应为 null")

	// 真实首字随后原样进入思考流，不与占位词混进正文。
	joined := strings.Join(frames, "\n")
	require.Contains(t, joined, "我们需要")
	require.Equal(t, 1, strings.Count(joined, `"reasoning_content":"`+state.Word()+" \""), "占位词只能出现一次")
}

func TestFastFirstTokenSkippedWhenUpstreamIsFast(t *testing.T) {
	// 上游在 500ms 窗口内就吐出真实首字：不应注入占位词。
	info := newFastFirstTokenChatInfo(time.Now())
	body := fastFirstTokenRoleFrame + "\n\n" + fastFirstTokenReasoningFrame + "\n\n" + "data: [DONE]\n\n"
	reader := io.NopCloser(strings.NewReader(body))
	c, recorder, resp := newFastFirstTokenStreamContext(t, info, reader)

	usage, apiErr := OaiStreamHandler(c, info, resp)
	require.Nil(t, apiErr)
	require.NotNil(t, usage)

	state := info.FastFirstToken
	require.NotNil(t, state)
	require.False(t, state.Emitted(), "真实首字先到，不应注入")
	require.False(t, strings.Contains(recorder.Body.String(), state.Word()+" "))
}

func TestFastFirstTokenSkippedWhenChannelDisabled(t *testing.T) {
	info := newFastFirstTokenChatInfo(time.Now().Add(-2 * time.Second))
	info.ChannelOtherSettings.FastFirstTokenEnabled = false
	body := fastFirstTokenRoleFrame + "\n\n" + fastFirstTokenReasoningFrame + "\n\n" + "data: [DONE]\n\n"
	reader := io.NopCloser(strings.NewReader(body))
	c, recorder, resp := newFastFirstTokenStreamContext(t, info, reader)

	usage, apiErr := OaiStreamHandler(c, info, resp)
	require.Nil(t, apiErr)
	require.NotNil(t, usage)
	require.Nil(t, info.FastFirstToken)
	frames := openaiPlanDataFrames(recorder.Body.String())
	require.GreaterOrEqual(t, len(frames), 2)
	// 首帧应是上游自己的 role 帧，而不是占位帧。
	require.Equal(t, "assistant", gjson.Get(frames[0], "choices.0.delta.role").String())
	require.Equal(t, "", gjson.Get(frames[0], "choices.0.delta.reasoning_content").String())
}

func TestFastFirstTokenSkippedForHiddenThinkingChannel(t *testing.T) {
	info := newFastFirstTokenChatInfo(time.Now().Add(-2 * time.Second))
	body := fastFirstTokenReasoningFrame + "\n\n" + "data: [DONE]\n\n"
	reader := io.NopCloser(strings.NewReader(body))
	c, recorder, resp := newFastFirstTokenStreamContext(t, info, reader)
	common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeCommand)
	common.SetContextKey(c, constant.ContextKeyCommandHideThinking, true)

	usage, apiErr := OaiStreamHandler(c, info, resp)
	require.Nil(t, apiErr)
	require.NotNil(t, usage)
	require.Nil(t, info.FastFirstToken)
	// 隐藏思考渠道连真实思考都要剥离，不应出现任何 reasoning_content。
	require.False(t, strings.Contains(recorder.Body.String(), "reasoning_content"))
}

func TestFastFirstTokenFoldsIntoThinkContent(t *testing.T) {
	// thinking_to_content 渠道：占位词应被折叠成 <think> 正文的开头，而不是
	// 单独出现在 reasoning_content 里，保持与后续真实思考一致的输出形态。
	info := newFastFirstTokenChatInfo(time.Now().Add(-2 * time.Second))
	info.ChannelSetting.ThinkingToContent = true
	info.ThinkingContentInfo.IsFirstThinkingContent = true

	reader, writer := io.Pipe()
	c, recorder, resp := newFastFirstTokenStreamContext(t, info, reader)

	go func() {
		defer writer.Close()
		_, _ = writer.Write([]byte(fastFirstTokenRoleFrame + "\n\n"))
		time.Sleep(50 * time.Millisecond)
		_, _ = writer.Write([]byte(fastFirstTokenReasoningFrame + "\n\n"))
		_, _ = writer.Write([]byte("data: [DONE]\n\n"))
	}()

	usage, apiErr := OaiStreamHandler(c, info, resp)
	require.Nil(t, apiErr)
	require.NotNil(t, usage)

	state := info.FastFirstToken
	require.NotNil(t, state)
	require.Truef(t, state.Emitted(), "skipped=%s", state.SkippedReason())

	frames := openaiPlanDataFrames(recorder.Body.String())
	require.GreaterOrEqual(t, len(frames), 3)
	first := frames[0]
	require.True(t, strings.HasPrefix(gjson.Get(first, "choices.0.delta.content").String(), "<think>\n"+state.Word()+" "))
	require.False(t, gjson.Get(first, "choices.0.delta.reasoning_content").Exists())
}
