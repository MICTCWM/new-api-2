// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package helper

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/require"

	"github.com/gin-gonic/gin"
)

// fastFirstTokenTestWriter 记录占位帧写入次数，并真的往下游写一帧，
// 便于断言「提交了 SSE 头 + 只写一次 + 帧序」。
type fastFirstTokenTestWriter struct {
	mu     sync.Mutex
	writes int
}

func (w *fastFirstTokenTestWriter) write(c *gin.Context) error {
	w.mu.Lock()
	w.writes++
	w.mu.Unlock()
	c.Render(-1, common.CustomEvent{Data: `data: {"placeholder":true}`})
	return nil
}

func (w *fastFirstTokenTestWriter) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

// newFastFirstTokenStreamFixture 组装一个「请求入口已就绪、上游响应头还没回来」的
// 场景：状态直接给定 deadline，写入器由测试控制。
func newFastFirstTokenStreamFixture(t *testing.T, delay time.Duration) (*gin.Context, *httptest.ResponseRecorder, *relaycommon.RelayInfo, *relaycommon.FastFirstTokenState, *fastFirstTokenTestWriter) {
	t.Helper()
	c, recorder := newFastFirstTokenTestContext()
	info := newFastFirstTokenInfo()
	state := relaycommon.NewFastFirstTokenState("The", time.Now().Add(delay))
	info.FastFirstToken = state
	writer := &fastFirstTokenTestWriter{}
	state.SetWriter(writer.write)
	t.Cleanup(func() {
		state.StopEmitter()
		state.WaitEmitters()
	})
	return c, recorder, info, state, writer
}

func waitEmitted(t *testing.T, state *relaycommon.FastFirstTokenState, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if state.Emitted() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestEnsureFastFirstTokenStreamEmitsWithoutUpstreamResponse 覆盖本轮改造的核心：
// 上游响应头一直没有回来（这里根本没有上游），占位帧仍然在定时点写到下游并 flush。
func TestEnsureFastFirstTokenStreamEmitsWithoutUpstreamResponse(t *testing.T) {
	c, recorder, info, state, writer := newFastFirstTokenStreamFixture(t, 50*time.Millisecond)

	require.NotNil(t, EnsureFastFirstTokenStream(c, info))
	waitEmitted(t, state, time.Second)

	require.True(t, state.Emitted(), "定时点到了就必须写出占位帧，不能等上游响应头")
	require.Equal(t, 1, writer.count())
	require.True(t, state.StreamCommitted(), "写占位帧之前必须提交 SSE 响应头")
	require.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
	require.Equal(t, 200, recorder.Code)
	require.Contains(t, recorder.Body.String(), `data: {"placeholder":true}`)
	require.Empty(t, state.SkippedReason())
}

// TestEnsureFastFirstTokenStreamSkipsWhenRealFirstArrivesFirst 保留原语义：
// 真实首字先到就绝不注入，也不提前提交 SSE 响应头（否则会白白锁死 200）。
func TestEnsureFastFirstTokenStreamSkipsWhenRealFirstArrivesFirst(t *testing.T) {
	c, recorder, info, state, writer := newFastFirstTokenStreamFixture(t, 120*time.Millisecond)

	state.MarkRealFirstDelta()
	EnsureFastFirstTokenStream(c, info)
	time.Sleep(250 * time.Millisecond)
	state.StopEmitter()
	state.WaitEmitters()

	require.False(t, state.Emitted())
	require.Equal(t, 0, writer.count())
	require.False(t, state.StreamCommitted())
	require.Empty(t, recorder.Header().Get("Content-Type"))
	require.Equal(t, "real_first_token_arrived", state.SkippedReason())
}

// TestEnsureFastFirstTokenStreamEmitsOnlyOnce 覆盖「只注入一次」：重复调用入口安装
// 不会写出第二个占位词。
func TestEnsureFastFirstTokenStreamEmitsOnlyOnce(t *testing.T) {
	c, _, info, state, writer := newFastFirstTokenStreamFixture(t, 30*time.Millisecond)

	require.NotNil(t, EnsureFastFirstTokenStream(c, info))
	waitEmitted(t, state, time.Second)
	// 重试路径会再次调用入口安装（同一个 info、同一个状态）。
	EnsureFastFirstTokenStream(c, info)
	startFastFirstTokenEmitter(c, state)
	time.Sleep(120 * time.Millisecond)
	state.StopEmitter()
	state.WaitEmitters()

	require.Equal(t, 1, writer.count(), "占位词只允许注入一次")
}

// TestFastFirstTokenEmitterStopsOnClientDisconnect 覆盖客户端提前断开：
// 定时点之前断开就不写，也不会留下会写已关闭连接的 goroutine。
func TestFastFirstTokenEmitterStopsOnClientDisconnect(t *testing.T) {
	c, recorder, info, state, writer := newFastFirstTokenStreamFixture(t, 120*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	c.Request = c.Request.WithContext(ctx)

	EnsureFastFirstTokenStream(c, info)
	cancel()
	state.StopEmitter()
	state.WaitEmitters()

	require.False(t, state.Emitted())
	require.Equal(t, 0, writer.count())
	require.Empty(t, recorder.Body.String())
}

// TestFastFirstTokenEmitterSurvivesRetryAttempt 覆盖重试：上一次尝试在上游快速失败、
// 占位词还没写就结束了，下一次尝试必须还能在同一个定时点（锚定请求到达时刻）注入。
func TestFastFirstTokenEmitterSurvivesRetryAttempt(t *testing.T) {
	c, _, info, state, writer := newFastFirstTokenStreamFixture(t, 150*time.Millisecond)

	// 第一次尝试：马上结束（模拟上游立刻 500）。
	EnsureFastFirstTokenStream(c, info)
	state.StopEmitter()
	state.WaitEmitters()
	require.False(t, state.Emitted())

	// 第二次尝试：同一个状态，定时点不变，到点照样注入。
	EnsureFastFirstTokenStream(c, info)
	waitEmitted(t, state, time.Second)
	state.StopEmitter()
	state.WaitEmitters()

	require.True(t, state.Emitted())
	require.Equal(t, 1, writer.count())
}

// TestWriteFastFirstTokenStreamErrorWritesErrorEventAndDone 覆盖「占位词已发出后上游
// 彻底失败」：不再改状态码，改为流内 error 事件 + [DONE]，且只写一次。
func TestWriteFastFirstTokenStreamErrorWritesErrorEventAndDone(t *testing.T) {
	c, recorder, info, state, _ := newFastFirstTokenStreamFixture(t, 20*time.Millisecond)
	EnsureFastFirstTokenStream(c, info)
	waitEmitted(t, state, time.Second)
	state.StopEmitter()
	state.WaitEmitters()

	apiErr := types.NewErrorWithStatusCode(
		context.DeadlineExceeded,
		types.ErrorCodeDoRequestFailed,
		504,
	)
	require.True(t, WriteFastFirstTokenStreamError(c, info, apiErr))
	body := recorder.Body.String()
	require.Contains(t, body, `data: {"error":`)
	require.True(t, strings.HasSuffix(strings.TrimSpace(body), "data: [DONE]"), "错误事件后必须补 [DONE]：%s", body)

	// 重复调用不会产生第二份错误事件。
	require.False(t, WriteFastFirstTokenStreamError(c, info, apiErr))
	require.Equal(t, strings.Count(recorder.Body.String(), "data: [DONE]"), 1)
}

// TestWriteFastFirstTokenStreamErrorSkippedWhenUncommitted 覆盖占位词没写出去的情况：
// 状态码还没提交，必须保持原有 JSON 错误语义，不能在流里写错误事件。
func TestWriteFastFirstTokenStreamErrorSkippedWhenUncommitted(t *testing.T) {
	c, recorder, info, _, _ := newFastFirstTokenStreamFixture(t, time.Hour)
	apiErr := types.NewErrorWithStatusCode(context.DeadlineExceeded, types.ErrorCodeDoRequestFailed, 504)

	require.False(t, WriteFastFirstTokenStreamError(c, info, apiErr))
	require.Empty(t, recorder.Body.String())
}
