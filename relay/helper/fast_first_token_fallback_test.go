// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package helper

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/require"

	"github.com/gin-gonic/gin"
)

// emittedFastFirstToken 造一个「占位词已经写出」的状态，并真的往 c 写一帧。
func emittedFastFirstToken(t *testing.T, c *gin.Context) *relaycommon.FastFirstTokenState {
	t.Helper()
	state := relaycommon.NewFastFirstTokenState("The", time.Now().Add(time.Hour))
	state.SetWriter(func(ctx *gin.Context) error {
		ctx.Render(-1, common.CustomEvent{Data: `data: {"placeholder":true}`})
		return nil
	})
	state.SetWriteGuard(func(fn func() error) error { return fn() })
	require.NoError(t, state.TryEmit(c))
	require.True(t, state.Emitted())
	return state
}

// TestEmptyStreamAfterFastFirstTokenStaysRetryable 覆盖本轮修复的核心语义：
// 占位词已经写出、流已提交 200 之后，上游这一路空响应仍然是「本次尝试失败」，
// 必须可以继续重试/兜底——所以这里既不写流内错误，也不能带 skip-retry 标记。
func TestEmptyStreamAfterFastFirstTokenStaysRetryable(t *testing.T) {
	c, recorder := newFastFirstTokenTestContext()
	info := newFastFirstTokenInfo()
	info.FastFirstToken = emittedFastFirstToken(t, c)
	info.StreamStatus = relaycommon.NewStreamStatus()
	info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonEOF, nil)

	err := emptyStreamResponseError(c, info)
	require.NotNil(t, err)
	require.False(t, types.IsSkipRetryError(err), "占位词已发出后的空响应仍必须可重试")
	require.Equal(t, http.StatusBadGateway, err.StatusCode)
	require.False(t, strings.Contains(recorder.Body.String(), `"error"`),
		"还不能收尾：要等所有候选渠道都失败后才发 error 事件，实际体：%s", recorder.Body.String())
}

// TestEmptyStreamAfterFastFirstTokenTimeoutStaysRetryable 覆盖「流空闲超时」：
// 504 本身是 always-skip-retry 的状态码，但占位词已发出时仍要换渠道，所以这里
// 不写流内错误、也不打 skip-retry，交给 relay 循环决定。
func TestEmptyStreamAfterFastFirstTokenTimeoutStaysRetryable(t *testing.T) {
	c, recorder := newFastFirstTokenTestContext()
	info := newFastFirstTokenInfo()
	info.FastFirstToken = emittedFastFirstToken(t, c)
	info.StreamStatus = relaycommon.NewStreamStatus()
	info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonTimeout, nil)

	err := emptyStreamResponseError(c, info)
	require.NotNil(t, err)
	require.False(t, types.IsSkipRetryError(err))
	require.Equal(t, http.StatusGatewayTimeout, err.StatusCode)
	require.False(t, strings.Contains(recorder.Body.String(), `"error"`))
}

// TestEmptyStreamWithoutFastFirstTokenKeepsTerminalContract 对照：没有占位词时
// 保持仓库原有契约——已提交就发流内错误并标记不可重试。
func TestEmptyStreamWithoutFastFirstTokenKeepsTerminalContract(t *testing.T) {
	c, recorder := newFastFirstTokenTestContext()
	info := newFastFirstTokenInfo()
	info.StreamStatus = relaycommon.NewStreamStatus()
	info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonEOF, nil)
	c.Render(-1, common.CustomEvent{Data: `data: {"choices":[{"delta":{"role":"assistant"}}]}`})

	err := emptyStreamResponseError(c, info)
	require.NotNil(t, err)
	require.True(t, types.IsSkipRetryError(err))
	require.True(t, strings.Contains(recorder.Body.String(), `"error"`))
}
