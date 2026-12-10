// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package common

import (
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// FastFirstTokenState 是「快速首字」的请求级状态。
//
// 网关在 chat 流式请求开始后的固定窗口内（0.5~1.4s）先向下游吐一个思考首字，
// 让客户端立刻看到首字，同时上游继续产出真实首字（reasoning_content）。真实首字
// 到达后按原有链路继续写入同一个思考流，因此下游看到的是「占位词 + 真实思考」，
// 计费、用量与首字耗时统计都不受影响（info.FirstResponseTime 仍由真实首字设置）。
//
// 顺序保证：占位帧与其它下游帧共用同一把流写锁（由 StreamScannerHandler 注入），
// 并且只在「尚无上游正文/思考增量写入」时写入，所以占位词永远不会插进真实思考中间。
type FastFirstTokenState struct {
	mu sync.Mutex

	word     string
	deadline time.Time

	writer func(*gin.Context) error
	guard  func(func() error) error
	// beforeWrite 在「确认要注入」之后、真正写帧之前执行一次（用于先提交 SSE 响应头）。
	// 放在这里而不是写锁包装器里，是因为「跳过一次注入」的分支不能顺手把 200 提交出去。
	beforeWrite func(*gin.Context) error

	// 流层状态：占位帧必须在「请求刚发出、上游响应头还没回来」的窗口内就能写出，
	// 所以流写锁、SSE 提交标记与定时注入 goroutine 都在请求入口登记，而不是等
	// 上游流建立之后。这些字段由 streamMu 保护（与业务字段的 mu 分开，避免写锁
	// 回调里再取 mu 造成锁序纠缠）。
	streamMu   sync.Mutex
	writeMu    *sync.Mutex
	committed  bool
	cancelLoop chan struct{}
	loopActive bool
	loops      sync.WaitGroup

	// 上游首个 chat chunk 的元数据；用上游自己的 id/model/created 可以让占位帧与
	// 后续真实帧保持同一条消息，避免按 id 聚合的客户端把它们拆成两条。
	observedID      string
	observedModel   string
	observedCreated int64

	realFirstAt time.Time
	emittedAt   time.Time
	skipped     string
}

// NewFastFirstTokenState 构造一次尝试的快速首字状态。deadline 是绝对时间点
// （请求开始时间 + 随机窗口），超过该时间点且仍无真实首字时立即注入。
func NewFastFirstTokenState(word string, deadline time.Time) *FastFirstTokenState {
	return &FastFirstTokenState{word: word, deadline: deadline}
}

// Word 返回本次选中的占位词（不含尾随空格）。
func (s *FastFirstTokenState) Word() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.word
}

// Deadline 返回注入时间点。
func (s *FastFirstTokenState) Deadline() time.Time {
	if s == nil {
		return time.Time{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deadline
}

// SetWriter 设置真正把占位帧写到下游的回调。回调在流写锁内执行。
func (s *FastFirstTokenState) SetWriter(writer func(*gin.Context) error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writer = writer
}

// SetWriteGuard 设置流写锁包装器（由 StreamScannerHandler 注入）。它保证占位帧
// 与 ping / 数据帧 / 结束帧互斥写入，不与处理 goroutine 并发写同一个 ResponseWriter。
func (s *FastFirstTokenState) SetWriteGuard(guard func(func() error) error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.guard = guard
}

// SetBeforeWrite 设置「写占位帧之前」的钩子（入口层用它提交 SSE 响应头并 flush）。
// 只在确认本次真的要注入时执行，跳过注入的分支不会触发。
func (s *FastFirstTokenState) SetBeforeWrite(beforeWrite func(*gin.Context) error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beforeWrite = beforeWrite
}

// ObserveChatChunk 记录上游首个 chat chunk 的 id/model/created。只在尚未观测到
// id 时解析一次，其它帧直接返回。
func (s *FastFirstTokenState) ObserveChatChunk(data string) {
	if s == nil || data == "" {
		return
	}
	s.mu.Lock()
	needObserve := s.observedID == "" && s.emittedAt.IsZero()
	s.mu.Unlock()
	if !needObserve {
		return
	}
	id := gjson.Get(data, "id").String()
	if id == "" {
		return
	}
	model := gjson.Get(data, "model").String()
	created := gjson.Get(data, "created").Int()
	s.mu.Lock()
	if s.observedID == "" {
		s.observedID = id
		s.observedModel = model
		s.observedCreated = created
	}
	s.mu.Unlock()
}

// ChatChunkMeta 返回占位帧应复用的上游元数据，未观测到上游帧时返回零值。
func (s *FastFirstTokenState) ChatChunkMeta() (id string, created int64, model string) {
	if s == nil {
		return "", 0, ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.observedID, s.observedCreated, s.observedModel
}

// MarkRealFirstDelta 标记上游真实首字（正文或思考增量）已经到达。之后不再注入
// 占位词；重复调用无副作用。
func (s *FastFirstTokenState) MarkRealFirstDelta() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.realFirstAt.IsZero() {
		s.realFirstAt = time.Now()
	}
}

// MarkSkipped 记录本次未注入的原因，便于排查。
func (s *FastFirstTokenState) MarkSkipped(reason string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.emittedAt.IsZero() || !s.realFirstAt.IsZero() || s.skipped != "" {
		return
	}
	s.skipped = reason
}

// TryEmit 在到点后尝试注入占位词。返回 nil 表示「已注入 / 按规则跳过 / 已尝试过」，
// 返回错误表示写下游失败（调用方只记录日志，不影响真实链路）。
func (s *FastFirstTokenState) TryEmit(c *gin.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	guard := s.guard
	writer := s.writer
	beforeWrite := s.beforeWrite
	s.mu.Unlock()
	if guard == nil || writer == nil {
		s.MarkSkipped("writer_unavailable")
		return nil
	}
	return guard(func() error {
		s.mu.Lock()
		if !s.emittedAt.IsZero() {
			s.mu.Unlock()
			return nil
		}
		if !s.realFirstAt.IsZero() {
			if s.skipped == "" {
				s.skipped = "real_first_token_arrived"
			}
			s.mu.Unlock()
			return nil
		}
		if c == nil || c.Request == nil || c.Request.Context().Err() != nil {
			s.skipped = "client_gone"
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()

		// 确认要注入之后才提交 SSE 响应头：占位帧写出前失败时状态码仍可改回错误码。
		if beforeWrite != nil {
			if err := beforeWrite(c); err != nil {
				s.mu.Lock()
				s.skipped = "commit_failed"
				s.mu.Unlock()
				return err
			}
		}
		if err := writer(c); err != nil {
			s.mu.Lock()
			s.skipped = "write_failed"
			s.mu.Unlock()
			return err
		}
		s.mu.Lock()
		s.emittedAt = time.Now()
		s.mu.Unlock()
		return nil
	})
}

// Emitted 报告占位词是否已经成功写到下游。
func (s *FastFirstTokenState) Emitted() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.emittedAt.IsZero()
}

// EmittedAt 返回注入时间点，未注入时为零值。
func (s *FastFirstTokenState) EmittedAt() time.Time {
	if s == nil {
		return time.Time{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.emittedAt
}

// SkippedReason 返回未注入原因，注入成功或尚未决策时为空。
func (s *FastFirstTokenState) SkippedReason() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.skipped
}

// WriteMutex 返回本次请求唯一的流写锁。占位帧与 ping / 数据帧 / 结束帧共用同一把
// 锁，因此无论谁先拿到锁都不会并发写同一个 ResponseWriter。请求入口先取一次，
// 后续 StreamScannerHandler 复用同一实例。
func (s *FastFirstTokenState) WriteMutex() *sync.Mutex {
	if s == nil {
		return new(sync.Mutex)
	}
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	if s.writeMu == nil {
		s.writeMu = new(sync.Mutex)
	}
	return s.writeMu
}

// MarkStreamCommitted 记下「已经向下游提交了 SSE 响应头」。一旦提交，HTTP 状态码
// 就不能再改，出错时只能在流内发错误事件。
func (s *FastFirstTokenState) MarkStreamCommitted() {
	if s == nil {
		return
	}
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	s.committed = true
}

// StreamCommitted 报告 SSE 响应头是否已经提交给下游。
func (s *FastFirstTokenState) StreamCommitted() bool {
	if s == nil {
		return false
	}
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	return s.committed
}

// BeginEmitter 为当前这次尝试申请启动定时注入 goroutine。返回 false 表示不该启动：
// 已经注入过（占位词只写一次），或同一时刻已有 goroutine 在等定时点。
//
// 每次上游尝试都重新申请，是为了让「上一次尝试在上游快速失败、占位词还没来得及写」
// 的情况能在下一次尝试里继续等到原定时点——注入窗口锚定请求到达时刻，不随重试重算。
func (s *FastFirstTokenState) BeginEmitter() (chan struct{}, bool) {
	if s == nil {
		return nil, false
	}
	s.mu.Lock()
	emitted := !s.emittedAt.IsZero()
	s.mu.Unlock()
	if emitted {
		return nil, false
	}
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	if s.loopActive {
		return nil, false
	}
	cancel := make(chan struct{})
	s.cancelLoop = cancel
	s.loopActive = true
	s.loops.Add(1)
	return cancel, true
}

// EndEmitter 标记定时 goroutine 已退出，允许下一次尝试重新申请。
func (s *FastFirstTokenState) EndEmitter() {
	if s == nil {
		return
	}
	s.streamMu.Lock()
	s.loopActive = false
	s.streamMu.Unlock()
	s.loops.Done()
}

// StopEmitter 通知正在等待定时点的 goroutine 放弃注入（handler 即将返回或本次尝试
// 已结束）。可重复调用。
func (s *FastFirstTokenState) StopEmitter() {
	if s == nil {
		return
	}
	s.streamMu.Lock()
	cancel := s.cancelLoop
	s.cancelLoop = nil
	s.streamMu.Unlock()
	if cancel != nil {
		select {
		case <-cancel:
		default:
			close(cancel)
		}
	}
}

// WaitEmitters 等待所有定时注入 goroutine 退出。必须在 gin.Context 被回收之前调用，
// 否则 goroutine 可能向已复用的 ResponseWriter 写入。
func (s *FastFirstTokenState) WaitEmitters() {
	if s == nil {
		return
	}
	s.loops.Wait()
}
