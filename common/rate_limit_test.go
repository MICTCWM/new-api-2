package common

import (
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInMemoryRateLimiterConcurrentInitAndAdmission(t *testing.T) {
	var l InMemoryRateLimiter
	var admitted atomic.Int32
	var workers sync.WaitGroup
	start := make(chan struct{})
	for range 32 {
		workers.Go(func() {
			<-start
			l.Init(time.Minute)
			if l.Request("shared", 7, 60) {
				admitted.Add(1)
			}
		})
	}
	close(start)
	workers.Wait()
	assert.Equal(t, int32(7), admitted.Load())
	assert.False(t, l.Request("shared", 7, 60))
	assert.True(t, l.Request("other", 7, 60))
}

func TestInMemoryRateLimiterSlidingSecondsAndDynamicLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l InMemoryRateLimiter
		l.Init(time.Minute)
		<-time.After(900 * time.Millisecond)
		require.True(t, l.Request("user", 2, 3))
		require.True(t, l.Request("user", 2, 3))
		<-time.After(100 * time.Millisecond)
		assert.False(t, l.Request("user", 2, 3))
		require.True(t, l.Request("user", 4, 3))
		require.True(t, l.Request("user", 4, 3))
		<-time.After(2*time.Second - time.Nanosecond)
		assert.False(t, l.Request("user", 4, 3))
		<-time.After(time.Nanosecond)
		assert.False(t, l.Request("user", 2, 3), "the second pair still fills the lowered limit")
		assert.True(t, l.Request("user", 4, 3))
		assert.True(t, l.Request("user", 4, 3))
		assert.False(t, l.Request("user", 4, 3))
		<-time.After(time.Second)
		assert.False(t, l.Request("user", 4, 4), "the wider window still contains the second pair")
		assert.True(t, l.Request("user", 3, 3))
		assert.False(t, l.Request("user", 3, 3))
	})
}

func TestInMemoryRateLimiterWidenAfterExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l InMemoryRateLimiter
		l.Init(20 * time.Minute)
		require.True(t, l.Request("user", 2, 60))
		<-time.After(60 * time.Second)
		require.True(t, l.Request("user", 2, 60))
		<-time.After(time.Second)
		assert.False(t, l.Request("user", 2, 120), "both admissions are inside the expanded window")
		assert.False(t, l.Request("user", 1, 60))
		assert.False(t, l.Request("user", 2, 120), "shrinking and widening in the same second preserves history")
		<-time.After(59 * time.Second)
		assert.True(t, l.Request("user", 2, 120), "the first admission is on the open boundary")
		assert.False(t, l.Request("user", 2, 120))
	})
}

func TestInMemoryRateLimiterWidenIndependentOfSweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var pending, swept InMemoryRateLimiter
		pending.Init(4 * time.Second)
		swept.Init(4 * time.Second)
		require.True(t, pending.Request("other", 1, 1))
		<-time.After(2 * time.Second)
		require.True(t, pending.Request("k", 1, 1))
		require.True(t, swept.Request("k", 1, 1))
		<-time.After(5 * time.Second)
		assert.True(t, pending.Request("k", 1, 10), "the next sweep is at t=8")
		assert.True(t, swept.Request("k", 1, 10), "the key was swept at t=6")
	})
}

func TestInMemoryRateLimiterDurationChangesUsePreviousRetention(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l InMemoryRateLimiter
		l.Init(4 * time.Second)
		require.True(t, l.Request("k", 1, 6))
		<-time.After(time.Second)
		require.True(t, l.Request("k", 2, 6))
		<-time.After(2 * time.Second)
		require.True(t, l.Request("k", 3, 6))
		<-time.After(3 * time.Second)
		assert.False(t, l.Request("k", 2, 10), "the old window retained t=1 beyond the TTL")
		require.True(t, l.Request("k", 3, 10), "t=0 expired at the old window boundary")

		assert.False(t, l.Request("k", 1, 1), "shrinking still counts the current second")
		assert.False(t, l.Request("k", 2, 10), "widening again counts t=3 and t=6")
		assert.True(t, l.Request("k", 3, 10), "shrinking discarded t=1 outside the TTL")
	})
}

func TestInMemoryRateLimiterWidenWithReservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l InMemoryRateLimiter
		l.Init(4 * time.Second)
		require.True(t, l.Request("k", 1, 1))
		slot, ok := l.Reserve("k", 2, 1)
		require.True(t, ok)
		<-time.After(5 * time.Second)
		next, ok := l.Reserve("k", 2, 10)
		require.True(t, ok, "only the in-flight reservation survived the old retention")
		assert.False(t, l.Request("k", 2, 10), "both slots are held")
		next.Finish(false)
		slot.Finish(true)
		<-time.After(5 * time.Second)
		assert.False(t, l.Request("k", 1, 10), "success counts from completion in the new window")
		assert.True(t, l.Request("k", 2, 10))
	})
}

func TestInMemoryRateLimiterRetainedSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l InMemoryRateLimiter
		l.Init(3 * time.Second)
		for range 5 {
			<-time.After(time.Second)
			for range 2 {
				slot, ok := l.Reserve("user", 2, 1)
				require.True(t, ok)
				slot.Finish(true)
			}
		}
		assert.False(t, l.Request("user", 6, 3), "three seconds of completions are retained")
		assert.True(t, l.Request("user", 7, 10), "history discarded beyond the TTL cannot be restored")
		<-time.After(4 * time.Second)
		assert.False(t, l.Request("user", 7, 10), "the active window can outlive the TTL")
	})
}

func TestInMemoryRateLimiterCleanupAndCompletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l InMemoryRateLimiter
		l.Init(time.Second)
		l.Init(time.Hour)
		require.True(t, l.Request("idle", 1, 1))
		require.True(t, l.Request("long", 1, 10))
		slot, ok := l.Reserve("held", 1, 2)
		require.True(t, ok)

		<-time.After(3 * time.Second)
		synctest.Wait()
		for i := range l.shards {
			assert.NotContains(t, l.shards[i].windows, "idle", "cold keys must expire without further traffic")
		}
		assert.False(t, l.Request("long", 1, 10))
		assert.False(t, l.Request("held", 1, 2), "a slow request holds its slot past the original window")
		slot.Finish(true)
		<-time.After(time.Second)
		assert.False(t, l.Request("held", 1, 2))
		<-time.After(time.Second)
		assert.True(t, l.Request("held", 1, 2), "success expires relative to completion")

		<-time.After(6 * time.Second)
		synctest.Wait()
		for i := range l.shards {
			assert.Empty(t, l.shards[i].windows)
		}
		slot, ok = l.Reserve("restart", 1, 1)
		require.True(t, ok)
		slot.Finish(false)
		<-time.After(2 * time.Second)
		synctest.Wait()
		for i := range l.shards {
			assert.Empty(t, l.shards[i].windows, "cleanup must resume after the limiter goes idle")
		}
	})
}

func TestInMemoryRateLimiterLimitBounds(t *testing.T) {
	var l InMemoryRateLimiter
	l.Init(0)
	assert.False(t, l.Request("negative", -1, 60))
	assert.True(t, l.Request("zero", 0, 60))
	assert.False(t, l.Request("zero", 0, 60))
	assert.True(t, l.Request("empty", 1, 0))
	assert.True(t, l.Request("empty", 1, -1))
	assert.True(t, l.Request("empty", 1, 60))
	assert.True(t, l.Request("large", math.MaxInt, math.MaxInt64))
	assert.False(t, l.Request("large", 1, 60))
}
