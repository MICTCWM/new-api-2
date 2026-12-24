package common

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sync/semaphore"
)

const KeyLongContextCounter = "long_context_counter"

var ErrLongContextTimeout = errors.New("long context admission timed out; please retry")

// Only admitted requests use this pool, so at most the heavy concurrency
// limit can wait for CPU, independently of the request waiting room.
type LongContextCounter struct {
	slots *semaphore.Weighted
	wait  time.Duration
}

func NewLongContextCounter(slots int64, wait time.Duration) *LongContextCounter {
	return &LongContextCounter{slots: semaphore.NewWeighted(slots), wait: wait}
}

// 结算在已准入的请求内同步执行。客户端断开或排队超时也必须完成计量。
func (p *LongContextCounter) CountForSettlement(count func() int) int {
	if p != nil {
		_ = p.slots.Acquire(context.Background(), 1)
		defer p.slots.Release(1)
	}
	return count()
}

func (p *LongContextCounter) Acquire(ctx context.Context) (func(), error) {
	wait, cancel := context.WithTimeout(ctx, p.wait)
	defer cancel()
	if err := p.slots.Acquire(wait, 1); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrLongContextTimeout
	}
	return func() { p.slots.Release(1) }, nil
}
