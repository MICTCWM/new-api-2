// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package helper

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/require"

	"github.com/gin-gonic/gin"
)

func newFastFirstTokenTestContext() (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	return c, recorder
}

// withFastFirstTokenRand 用固定随机源跑一段测试，结束后恢复真实随机源。
func withFastFirstTokenRand(t *testing.T, pick func(n int64) int64, fn func()) {
	t.Helper()
	previous := fastFirstTokenRandInt63n
	fastFirstTokenRandInt63n = pick
	t.Cleanup(func() { fastFirstTokenRandInt63n = previous })
	fn()
}

func TestFastFirstTokenWordTotal(t *testing.T) {
	// 权重取自首个思考单词的历史请求数，总和必须与词表一致。
	require.Equal(t, int64(31905), FastFirstTokenWordTotal())
}

func TestPickFastFirstTokenWordFollowsTable(t *testing.T) {
	var cumulative int64
	boundaries := make([]int64, 0, len(fastFirstTokenWordTable))
	for _, word := range fastFirstTokenWordTable {
		cumulative += word.weight
		boundaries = append(boundaries, cumulative)
	}

	// 每个区间的第一个位置必须命中对应的词，最后一个位置必须命中最后一个词。
	for i, word := range fastFirstTokenWordTable {
		word := word
		index := i
		withFastFirstTokenRand(t, func(int64) int64 {
			start := int64(0)
			if index > 0 {
				start = boundaries[index-1]
			}
			return start
		}, func() {
			require.Equal(t, word.text, PickFastFirstTokenWord())
		})
	}

	withFastFirstTokenRand(t, func(n int64) int64 { return n - 1 }, func() {
		require.Equal(t, "There's", PickFastFirstTokenWord())
	})
}

func TestPickFastFirstTokenWordUniformRank(t *testing.T) {
	// 用等距采样覆盖整张词表，确认累计权重映射没有越界或漏掉词。
	seen := make(map[string]bool, len(fastFirstTokenWordTable))
	for _, sample := range []int64{0, 5000, 12000, 20000, 26000, 31000, 31904} {
		sample := sample
		withFastFirstTokenRand(t, func(int64) int64 { return sample }, func() {
			seen[PickFastFirstTokenWord()] = true
		})
	}
	require.Greater(t, len(seen), 3)
}

func TestPickFastFirstTokenDelayWithinWindow(t *testing.T) {
	span := int64(FastFirstTokenMaxDelay - FastFirstTokenMinDelay)

	withFastFirstTokenRand(t, func(int64) int64 { return 0 }, func() {
		require.Equal(t, FastFirstTokenMinDelay, PickFastFirstTokenDelay())
	})
	withFastFirstTokenRand(t, func(n int64) int64 { return n - 1 }, func() {
		require.Equal(t, FastFirstTokenMaxDelay, PickFastFirstTokenDelay())
	})

	for i := 0; i < 200; i++ {
		delay := PickFastFirstTokenDelay()
		require.GreaterOrEqual(t, delay, FastFirstTokenMinDelay)
		require.LessOrEqual(t, delay, FastFirstTokenMaxDelay)
	}
	require.Equal(t, int64(900), span/1e6) // 0.5s~1.4s 共 900ms
}

func newFastFirstTokenInfo() *relaycommon.RelayInfo {
	info := &relaycommon.RelayInfo{
		StartTime:       time.Now(),
		IsStream:        true,
		RelayMode:       relayconstant.RelayModeChatCompletions,
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "deepseek-v4.1-flash",
	}
	info.ChannelMeta = &relaycommon.ChannelMeta{}
	info.UpstreamModelName = "deepseek-v4.1-flash"
	info.ChannelOtherSettings.FastFirstTokenEnabled = true
	return info
}

func TestFastFirstTokenEligible(t *testing.T) {
	base := func() (*gin.Context, *relaycommon.RelayInfo) {
		c, _ := newFastFirstTokenTestContext()
		return c, newFastFirstTokenInfo()
	}

	{
		c, info := base()
		require.True(t, FastFirstTokenEligible(c, info), "chat 流式 + 开关开启应命中")
	}

	cases := []struct {
		name   string
		mutate func(c *gin.Context, info *relaycommon.RelayInfo)
	}{
		{"开关关闭", func(_ *gin.Context, info *relaycommon.RelayInfo) {
			info.ChannelOtherSettings.FastFirstTokenEnabled = false
		}},
		{"非流式", func(_ *gin.Context, info *relaycommon.RelayInfo) { info.IsStream = false }},
		{"假飞流", func(_ *gin.Context, info *relaycommon.RelayInfo) { info.FakeNonStream = true }},
		{"Claude 协议", func(_ *gin.Context, info *relaycommon.RelayInfo) { info.RelayFormat = types.RelayFormatClaude }},
		{"Responses 协议", func(_ *gin.Context, info *relaycommon.RelayInfo) { info.RelayFormat = types.RelayFormatOpenAIResponses }},
		{"Gemini 协议", func(_ *gin.Context, info *relaycommon.RelayInfo) { info.RelayFormat = types.RelayFormatGemini }},
		{"非 chat 模式", func(_ *gin.Context, info *relaycommon.RelayInfo) { info.RelayMode = relayconstant.RelayModeCompletions }},
		{"音频模型", func(_ *gin.Context, info *relaycommon.RelayInfo) { info.UpstreamModelName = "gpt-4o-audio-preview" }},
		{"Command 隐藏思考", func(c *gin.Context, _ *relaycommon.RelayInfo) {
			common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeCommand)
			common.SetContextKey(c, constant.ContextKeyCommandHideThinking, true)
		}},
	}
	for _, tc := range cases {
		c, info := base()
		tc.mutate(c, info)
		require.Falsef(t, FastFirstTokenEligible(c, info), "不应命中：%s", tc.name)
	}

	// 非 Command 渠道的隐藏思考标记不影响判定。
	c, info := base()
	common.SetContextKey(c, constant.ContextKeyChannelType, 1)
	common.SetContextKey(c, constant.ContextKeyCommandHideThinking, true)
	require.True(t, FastFirstTokenEligible(c, info))

	// nil 安全。
	require.False(t, FastFirstTokenEligible(nil, info))
	require.False(t, FastFirstTokenEligible(c, nil))
}

func TestPrepareFastFirstTokenInstallsState(t *testing.T) {
	c, _ := newFastFirstTokenTestContext()
	info := newFastFirstTokenInfo()
	start := info.StartTime

	state := PrepareFastFirstToken(c, info, nil)
	require.NotNil(t, state)
	require.Same(t, state, info.FastFirstToken)

	require.NotEmpty(t, state.Word())
	wordFound := false
	for _, word := range fastFirstTokenWordTable {
		if word.text == state.Word() {
			wordFound = true
			break
		}
	}
	require.True(t, wordFound, "占位词必须来自词表")
	deadline := state.Deadline()
	require.False(t, deadline.Before(start.Add(FastFirstTokenMinDelay)))
	require.False(t, deadline.After(start.Add(FastFirstTokenMaxDelay)))

	// 不适用时不安装，且不污染 info。
	c2, _ := newFastFirstTokenTestContext()
	info2 := newFastFirstTokenInfo()
	info2.ChannelOtherSettings.FastFirstTokenEnabled = false
	require.Nil(t, PrepareFastFirstToken(c2, info2, nil))
	require.Nil(t, info2.FastFirstToken)
}

func TestBuildFastFirstTokenChunk(t *testing.T) {
	c, _ := newFastFirstTokenTestContext()
	info := newFastFirstTokenInfo()
	state := relaycommon.NewFastFirstTokenState("The", time.Now())
	state.ObserveChatChunk(`{"id":"chatcmpl-upstream","object":"chat.completion.chunk","created":1796870074,"model":"deepseek-v4.1-flash-1017"}`)

	chunk := BuildFastFirstTokenChunk(c, info, state)
	require.Regexp(t, `^chatcmpl-[A-Za-z0-9]{24}$`, chunk.Id)
	require.NotEqual(t, "chatcmpl-upstream", chunk.Id)
	require.Equal(t, int64(1796870074), chunk.Created)
	require.Equal(t, "deepseek-v4.1-flash-1017", chunk.Model)
	require.Equal(t, "chat.completion.chunk", chunk.Object)
	require.Nil(t, chunk.Usage, "占位帧不带 usage")
	require.Len(t, chunk.Choices, 1)
	require.Equal(t, 0, chunk.Choices[0].Index)
	require.Nil(t, chunk.Choices[0].FinishReason, "占位帧不带 finish_reason")
	require.Equal(t, "assistant", chunk.Choices[0].Delta.Role)
	require.Equal(t, "", chunk.Choices[0].Delta.GetContentString(), "占位词只进思考，不进正文")
	require.Equal(t, "The ", chunk.Choices[0].Delta.GetReasoningContent())

	// 未观测到上游首帧时，用网关请求号兜底，而不是空 id。
	c2, _ := newFastFirstTokenTestContext()
	chunk2 := BuildFastFirstTokenChunk(c2, info, relaycommon.NewFastFirstTokenState("User", time.Now()))
	require.Regexp(t, `^chatcmpl-[A-Za-z0-9]{24}$`, chunk2.Id)
	require.Equal(t, "User ", chunk2.Choices[0].Delta.GetReasoningContent())
	require.Equal(t, "deepseek-v4.1-flash", chunk2.Model)

	// 序列化后必须仍是合法的 chat chunk，且 reasoning_content 位于 delta 内。
	data, err := common.Marshal(chunk)
	require.NoError(t, err)
	var decoded dto.ChatCompletionsStreamResponse
	require.NoError(t, common.Unmarshal(data, &decoded))
	require.Equal(t, "The ", decoded.Choices[0].Delta.GetReasoningContent())
}
