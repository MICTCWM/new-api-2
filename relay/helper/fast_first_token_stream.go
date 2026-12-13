// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package helper

import (
	"fmt"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/bytedance/gopkg/util/gopool"

	"github.com/gin-gonic/gin"
)

// fastFirstTokenStreamErrorWrittenKey 记录「已经在流内写过错误事件」，
// 保证同一次请求只写一份错误事件 + [DONE]。
const fastFirstTokenStreamErrorWrittenKey = "fast_first_token_stream_error_written"

// FastFirstTokenWriterProvider 让 adaptor 在请求入口就装好自己的占位帧写入器。
//
// 「快速首字」的占位帧必须在 0.5~1.4s 窗口内到达下游，而上游响应头可能晚于窗口
// 才回来，所以写入器不能等到 DoResponse 阶段再装。适配器实现该接口即可让入口层
// 提前用自己的帧状态机写占位帧（例如 OpenAI 适配器要复用 thinking_to_content 折叠）。
type FastFirstTokenWriterProvider interface {
	FastFirstTokenWriter(info *relaycommon.RelayInfo) func(*gin.Context) error
}

// EnsureFastFirstTokenStream 在请求入口把「快速首字」的流写锁、写入器与定时注入
// goroutine 全部就绪，使占位帧完全不依赖上游响应头是否已经返回。
//
// 关键点：
//   - SSE 响应头的提交发生在注入那一刻（写占位帧之前），而不是上游流建立时。
//     这样占位词没写出去之前失败，仍然可以按原本的 HTTP 状态码返回 JSON 错误；
//     一旦占位词写出，状态码就固定为 200，后续失败只能在流内发错误事件。
//   - 流写锁与 StreamScannerHandler 共用同一实例，占位帧不会与 ping / 数据帧 /
//     结束帧并发写同一个 ResponseWriter。
//   - 调用方必须在本此尝试结束前调用 StopEmitter + WaitEmitters，避免 goroutine
//     在 gin 回收 context 之后继续写。
func EnsureFastFirstTokenStream(c *gin.Context, info *relaycommon.RelayInfo) *relaycommon.FastFirstTokenState {
	if c == nil || info == nil || info.FastFirstToken == nil {
		return nil
	}
	state := info.FastFirstToken
	mutex := state.WriteMutex()
	state.SetWriteGuard(func(fn func() error) error {
		mutex.Lock()
		defer mutex.Unlock()
		ExtendWriteDeadline(c)
		return fn()
	})
	// 提交 SSE 响应头挂在「确认要注入」之后：跳过注入的分支不能顺手把 200 提交出去，
	// 否则上游在窗口前失败时就没法再返回真正的错误状态码。
	state.SetBeforeWrite(func(ctx *gin.Context) error {
		return commitFastFirstTokenStream(ctx, state)
	})
	startFastFirstTokenEmitter(c, state)
	return state
}

// commitFastFirstTokenStream 在真正写占位帧之前提交 SSE 响应头并 flush 一次，
// 让客户端立刻拿到 200 + text/event-stream，不必等上游首帧。
func commitFastFirstTokenStream(c *gin.Context, state *relaycommon.FastFirstTokenState) error {
	if c == nil || c.Writer == nil {
		return fmt.Errorf("response writer is unavailable")
	}
	if state != nil && state.StreamCommitted() {
		return nil
	}
	SetEventStreamHeaders(c)
	c.Writer.WriteHeaderNow()
	if err := FlushWriter(c); err != nil {
		return err
	}
	if state != nil {
		state.MarkStreamCommitted()
	}
	return nil
}

// startFastFirstTokenEmitter 启动（或复用）定时注入 goroutine。到点即写占位帧并
// flush，之后继续由上游真实帧接管同一个思考流。
func startFastFirstTokenEmitter(c *gin.Context, state *relaycommon.FastFirstTokenState) {
	if c == nil || state == nil {
		return
	}
	cancel, ok := state.BeginEmitter()
	if !ok {
		return
	}
	gopool.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				logger.LogError(c, fmt.Sprintf("fast first token goroutine panic: %v", r))
			}
			state.EndEmitter()
		}()
		timer := time.NewTimer(time.Until(state.Deadline()))
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-cancel:
			state.MarkSkipped("stream_closed")
			return
		case <-requestContextDoneChan(c):
			state.MarkSkipped("client_gone")
			return
		}
		if err := state.TryEmit(c); err != nil {
			// 写下游失败通常意味着客户端已断开，按跳过处理，不影响真实链路。
			logger.LogError(c, "fast first token emit failed: "+err.Error())
		} else if state.Emitted() {
			logger.LogDebug(c, fmt.Sprintf("fast first token emitted: word=%q", state.Word()))
		} else {
			logger.LogDebug(c, "fast first token skipped: "+state.SkippedReason())
		}
	})
}

// requestContextDoneChan 返回客户端连接的结束信号；没有 ctx 时返回 nil（永久阻塞）。
func requestContextDoneChan(c *gin.Context) <-chan struct{} {
	if c == nil || c.Request == nil {
		return nil
	}
	return c.Request.Context().Done()
}

// WriteFastFirstTokenStreamError 在「占位词已经写出、HTTP 200 已提交」之后上游彻底
// 失败时收尾：在已建立的流内发一个 error 事件并补 [DONE]，让下游不会一直挂着等。
//
// 此时不能再改状态码：客户端已经收到 200 + 占位帧。日志侧由 controller 的最终错误
// 日志记录（fast_first_token 标记会一并写入），与下游收到的错误事件同口径。
func WriteFastFirstTokenStreamError(c *gin.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) bool {
	if c == nil || c.Writer == nil || apiErr == nil {
		return false
	}
	if c.GetBool(fastFirstTokenStreamErrorWrittenKey) {
		return false
	}
	if !c.Writer.Written() {
		// 还没提交，交给常规 JSON 错误路径，不改原来的语义。
		return false
	}
	c.Set(fastFirstTokenStreamErrorWrittenKey, true)
	if requestContextDone(c) {
		return false
	}

	var mutex *sync.Mutex
	if info != nil && info.FastFirstToken != nil {
		mutex = info.FastFirstToken.WriteMutex()
	} else {
		mutex = new(sync.Mutex)
	}
	mutex.Lock()
	defer mutex.Unlock()

	ExtendWriteDeadline(c)
	var publicError any = apiErr.ToOpenAIError()
	if service.FingerprintErrorBodyEnabled() && service.FingerprintSanitizeApplies(c) {
		publicError = service.BuildClientError(c, apiErr)
	}
	body, err := common.Marshal(map[string]any{"error": publicError})
	if err != nil {
		logger.LogError(c, "failed to marshal fast first token stream error: "+err.Error())
		return false
	}
	c.Render(-1, common.CustomEvent{Data: "data: " + string(body)})
	c.Render(-1, common.CustomEvent{Data: "data: [DONE]"})
	_ = FlushWriter(c)
	return true
}

// MarkFastFirstTokenStreamErrorWritten 标记错误事件已由别处写过（例如空响应收尾），
// 避免最终错误处理再补一份。
func MarkFastFirstTokenStreamErrorWritten(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(fastFirstTokenStreamErrorWrittenKey, true)
}
