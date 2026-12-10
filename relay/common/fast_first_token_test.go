// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package common

import (
	"context"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gin-gonic/gin"
)

func newFastFirstTokenStateContext() *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	return c
}

func TestFastFirstTokenStateEmitOnce(t *testing.T) {
	c := newFastFirstTokenStateContext()
	state := NewFastFirstTokenState("The", time.Now())

	var writes int32
	state.SetWriter(func(*gin.Context) error {
		atomic.AddInt32(&writes, 1)
		return nil
	})
	state.SetWriteGuard(func(fn func() error) error { return fn() })

	require.False(t, state.Emitted())
	require.NoError(t, state.TryEmit(c))
	require.True(t, state.Emitted())
	require.False(t, state.EmittedAt().IsZero())

	// 第二次调用必须直接返回，不能重复注入。
	require.NoError(t, state.TryEmit(c))
	require.Equal(t, int32(1), atomic.LoadInt32(&writes))
	require.Empty(t, state.SkippedReason())
}

func TestFastFirstTokenStateSkipAfterRealFirstDelta(t *testing.T) {
	c := newFastFirstTokenStateContext()
	state := NewFastFirstTokenState("Now", time.Now())

	var writes int32
	state.SetWriter(func(*gin.Context) error {
		atomic.AddInt32(&writes, 1)
		return nil
	})
	state.SetWriteGuard(func(fn func() error) error { return fn() })

	state.MarkRealFirstDelta()
	require.NoError(t, state.TryEmit(c))
	require.False(t, state.Emitted())
	require.Equal(t, int32(0), atomic.LoadInt32(&writes))
	require.Equal(t, "real_first_token_arrived", state.SkippedReason())
}

func TestFastFirstTokenStateSkipWhenClientGone(t *testing.T) {
	c := newFastFirstTokenStateContext()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Request = c.Request.WithContext(ctx)

	state := NewFastFirstTokenState("Let", time.Now())
	var writes int32
	state.SetWriter(func(*gin.Context) error {
		atomic.AddInt32(&writes, 1)
		return nil
	})
	state.SetWriteGuard(func(fn func() error) error { return fn() })

	require.NoError(t, state.TryEmit(c))
	require.False(t, state.Emitted())
	require.Equal(t, int32(0), atomic.LoadInt32(&writes))
	require.Equal(t, "client_gone", state.SkippedReason())
}

func TestFastFirstTokenStateWithoutGuardOrWriter(t *testing.T) {
	c := newFastFirstTokenStateContext()

	state := NewFastFirstTokenState("So", time.Now())
	state.SetWriter(func(*gin.Context) error { return nil })
	require.NoError(t, state.TryEmit(c))
	require.False(t, state.Emitted())
	require.Equal(t, "writer_unavailable", state.SkippedReason())

	state2 := NewFastFirstTokenState("So", time.Now())
	require.NoError(t, state2.TryEmit(c))
	require.False(t, state2.Emitted())

	// nil state 必须安全。
	var nilState *FastFirstTokenState
	require.NoError(t, nilState.TryEmit(c))
	require.False(t, nilState.Emitted())
	require.Empty(t, nilState.Word())
	require.Empty(t, nilState.SkippedReason())
}

func TestFastFirstTokenStateObserveChatChunk(t *testing.T) {
	state := NewFastFirstTokenState("Good", time.Now())
	state.ObserveChatChunk(`{"id":"chatcmpl-1","created":1796870074,"model":"upstream-model"}`)

	id, created, model := state.ChatChunkMeta()
	require.Equal(t, "chatcmpl-1", id)
	require.Equal(t, int64(1796870074), created)
	require.Equal(t, "upstream-model", model)

	// 只记录首个带 id 的帧。
	state.ObserveChatChunk(`{"id":"chatcmpl-2","created":1796870080,"model":"other-model"}`)
	id, created, model = state.ChatChunkMeta()
	require.Equal(t, "chatcmpl-1", id)
	require.Equal(t, int64(1796870074), created)
	require.Equal(t, "upstream-model", model)

	// 无 id 的帧（例如非 chat 协议）不污染元数据。
	fresh := NewFastFirstTokenState("Good", time.Now())
	fresh.ObserveChatChunk(`{"type":"message_start","message":{"id":"msg_1"}}`)
	id, _, model = fresh.ChatChunkMeta()
	require.Empty(t, id)
	require.Empty(t, model)
	require.Equal(t, "Good", fresh.Word())
}

func TestFastFirstTokenStateMarkSkippedIsSticky(t *testing.T) {
	state := NewFastFirstTokenState("No", time.Now())
	state.MarkSkipped("client_gone")
	state.MarkSkipped("stream_closed")
	require.Equal(t, "client_gone", state.SkippedReason())

	// 已注入后不再记录跳过原因。
	emitted := NewFastFirstTokenState("No", time.Now())
	emitted.SetWriter(func(*gin.Context) error { return nil })
	emitted.SetWriteGuard(func(fn func() error) error { return fn() })
	require.NoError(t, emitted.TryEmit(newFastFirstTokenStateContext()))
	emitted.MarkSkipped("stream_closed")
	require.Empty(t, emitted.SkippedReason())
}

func TestFastFirstTokenStateWriteGuardSerializesWriters(t *testing.T) {
	c := newFastFirstTokenStateContext()
	state := NewFastFirstTokenState("Wait", time.Now())

	var active int32
	var maxActive int32
	var writes int32
	state.SetWriter(func(*gin.Context) error {
		current := atomic.AddInt32(&active, 1)
		for {
			prev := atomic.LoadInt32(&maxActive)
			if current <= prev || atomic.CompareAndSwapInt32(&maxActive, prev, current) {
				break
			}
		}
		time.Sleep(2 * time.Millisecond)
		atomic.AddInt32(&active, -1)
		atomic.AddInt32(&writes, 1)
		return nil
	})

	var mu sync.Mutex
	state.SetWriteGuard(func(fn func() error) error {
		mu.Lock()
		defer mu.Unlock()
		return fn()
	})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			require.NoError(t, state.TryEmit(c))
		}()
	}
	wg.Wait()

	require.Equal(t, int32(1), atomic.LoadInt32(&writes), "并发调用也只能注入一次")
	require.Equal(t, int32(1), atomic.LoadInt32(&maxActive), "写回调必须串行")
}
