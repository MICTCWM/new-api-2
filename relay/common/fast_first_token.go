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
