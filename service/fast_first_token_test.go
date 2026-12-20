// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"testing"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAppendFastFirstTokenOtherOnlyWhenEmitted(t *testing.T) {
	other := map[string]interface{}{}

	// 未开启 / 未生效：不得出现标记。
	AppendFastFirstTokenOther(&relaycommon.RelayInfo{}, other)
	require.NotContains(t, other, "fast_first_token")
	AppendFastFirstTokenOther(nil, other)
	require.NotContains(t, other, "fast_first_token")

	// 装了状态但没真正写出（真实首字先到 / 客户端断开）：同样不得出现标记。
	info := &relaycommon.RelayInfo{}
	state := relaycommon.NewFastFirstTokenState("The", time.Now())
	state.MarkRealFirstDelta()
	info.FastFirstToken = state
	AppendFastFirstTokenOther(info, other)
	require.NotContains(t, other, "fast_first_token")

	// 真正写出后：标记为 true，且不改写 other 里的真实首字耗时。
	emittedInfo := &relaycommon.RelayInfo{}
	emittedState := relaycommon.NewFastFirstTokenState("The", time.Now())
	emittedState.SetWriter(func(*gin.Context) error { return nil })
	emittedState.SetWriteGuard(func(fn func() error) error { return fn() })
	require.NoError(t, emittedState.TryEmit(ginJSONContext(t, "/v1/chat/completions", "{}")))
	emittedInfo.FastFirstToken = emittedState

	emittedOther := map[string]interface{}{"frt": 8000.0}
	AppendFastFirstTokenOther(emittedInfo, emittedOther)
	require.Equal(t, true, emittedOther["fast_first_token"])
	require.Equal(t, 8000.0, emittedOther["frt"], "首字耗时仍是真实首字")
}

func TestRewriteStreamChunkImmediateSkipsHoldBack(t *testing.T) {
	// 改写规则会把可能的匹配前缀扣在缓冲里；占位帧必须绕开缓冲，否则“提前首字”
	// 会被拖到后续文本到达才送达。
	withResponseRewriteSetting(t, true, nil, true, []operation_setting.ResponseRewriteRule{
		rewriteRule("r1", nil, "abcdef", "X"),
	})
	c := newResponseRewriteContext(t, types.RelayFormatOpenAI, "req-model", "up-model")

	chunk := `{"id":"chatcmpl-1","object":"chat.completion.chunk","model":"up-model","choices":[{"index":0,"delta":{"role":"assistant","content":"","reasoning_content":"abcde"}}]}`

	bufferedFrames, bufferedHandled := RewriteStreamChunk(c, chunk)
	require.True(t, bufferedHandled)
	require.Len(t, bufferedFrames, 1)
	require.Equal(t, "", gjson.Get(bufferedFrames[0].JSON, "choices.0.delta.reasoning_content").String(),
		"带改写规则时普通通道会把前缀扣住")

	immediateFrames, immediateHandled := RewriteStreamChunkImmediate(c, chunk)
	require.True(t, immediateHandled)
	require.Len(t, immediateFrames, 1)
	require.Equal(t, "abcde", gjson.Get(immediateFrames[0].JSON, "choices.0.delta.reasoning_content").String(),
		"立即通道必须原样发出")
	require.Equal(t, "req-model", gjson.Get(immediateFrames[0].JSON, "model").String(),
		"模型名改写仍然生效")
	require.Equal(t, "", immediateFrames[0].Event)
}

func TestRewriteStreamChunkImmediateWithoutRewriter(t *testing.T) {
	// 没有安装改写器时，普通通道和立即通道都必须返回由响应规范化接管的帧，
	// 保证占位帧在默认配置下也能立即写出 gateway id 与标准 null 字段。
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	c.Set("original_model", "req-model")

	chunk := `{"id":"chatcmpl-1","object":"chat.completion.chunk","model":"req-model","choices":[{"index":0,"delta":{"reasoning_content":"The "}}]}`

	frames, handled := RewriteStreamChunk(c, chunk)
	require.True(t, handled)
	require.Len(t, frames, 1)
	immediateFrames, immediateHandled := RewriteStreamChunkImmediate(c, chunk)
	require.True(t, immediateHandled, "立即通道必须能直接写出规范化后的占位帧")
	require.Len(t, immediateFrames, 1)
	require.Equal(t, GetGatewayResponseID(c), gjson.Get(immediateFrames[0].JSON, "id").String())
	require.Equal(t, "The ", gjson.Get(immediateFrames[0].JSON, "choices.0.delta.reasoning_content").String())
}
