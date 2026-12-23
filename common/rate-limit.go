package common

import (
	"hash/maphash"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type InMemoryRateLimiter struct {
	once          sync.Once
	seed          maphash.Seed
	ttl           int64
	sweepInterval time.Duration
	activeShards  atomic.Int32
	shards        [64]rateLimitShard
}

type rateLimitShard struct {
	mu      sync.Mutex
	windows map[string]*rateLimitWindow
	keys    []string
}

type rateLimitBucket struct {
	second int64
	count  int
}

type rateLimitWindow struct {
	current   rateLimitBucket
	count     int
	inFlight  int
	duration  int64
	retention int64
	older     []rateLimitBucket
	active    int // count includes older[active:] and current
}

// Init sets the TTL once. A non-positive TTL disables key cleanup.
// Each key retains at most max(TTL rounded up to seconds, active duration)
// occupied seconds. Widening a window cannot restore history past that bound.
func (l *InMemoryRateLimiter) Init(expirationDuration time.Duration) {
	l.once.Do(func() {
		l.seed = maphash.MakeSeed()
		if expirationDuration > 0 {
			l.ttl = 1 + int64((expirationDuration-1)/time.Second)
			l.sweepInterval = max(time.Second, expirationDuration)
		}
	})
}

// Only the sweep can empty a shard. The 0 -> 1 transition starts a timer;
// the matching 1 -> 0 transition relinquishes it even if a new key races in.
func (l *InMemoryRateLimiter) sweep() {
	for i := range l.shards {
		if l.shards[i].sweep() && l.activeShards.Add(-1) == 0 {
			return
		}
	}
	time.AfterFunc(l.sweepInterval, l.sweep)
}

func (s *rateLimitShard) sweep() (emptied bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.keys) == 0 {
		return false
	}
	now := time.Now().Unix()
	// Only appends can intervene between batches. Walk backwards so a
	// swap on deletion never skips an unexamined key.
	for i := len(s.keys) - 1; i >= 0; i-- {
		key := s.keys[i]
		w := s.windows[key]
		last := w.current
		if last.count == 0 && len(w.older) > 0 {
			last = w.older[len(w.older)-1]
		}
		if w.inFlight == 0 && (last.count == 0 || now-last.second >= w.retention) {
			delete(s.windows, key)
			end := len(s.keys) - 1
			s.keys[i] = s.keys[end]
			s.keys[end] = ""
			s.keys = s.keys[:end]
		}
		if i > 0 && i%64 == 0 {
			s.mu.Unlock()
			s.mu.Lock()
			now = time.Now().Unix()
		}
	}
	if len(s.keys) != 0 {
		return false
	}
	s.windows = nil
	s.keys = nil
	return true
}

func (w *rateLimitWindow) advance(now int64) {
	if now-w.current.second >= w.retention {
		w.current = rateLimitBucket{second: now}
		w.count, w.active, w.older = 0, 0, nil
		return
	}
	if now > w.current.second {
		if w.current.count > 0 {
			w.older = append(w.older, w.current)
		}
		w.current = rateLimitBucket{second: now}
	}
	// The counting boundary moves both ways; only retention discards buckets.
	for w.active < len(w.older) && now-w.older[w.active].second >= w.duration {
		w.count -= w.older[w.active].count
		w.active++
	}
	for w.active > 0 && now-w.older[w.active-1].second < w.duration {
		w.active--
		w.count += w.older[w.active].count
	}
	for w.active > 0 && now-w.older[0].second >= w.retention {
		w.older = w.older[1:]
		w.active--
	}
}

func (w *rateLimitWindow) record() {
	w.current.count++
	w.count++
}

// Request counts admissions in (now-duration, now], in Unix seconds.
func (l *InMemoryRateLimiter) Request(key string, maxRequestNum int, duration int64) bool {
	return l.take(key, maxRequestNum, duration, nil)
}

// RateLimitReservation holds one slot until the caller reports the result.
// Do not copy a live reservation.
type RateLimitReservation struct {
	shard  *rateLimitShard
	window *rateLimitWindow
}

// Reserve counts in-flight requests against the same bound as Request. On
// admission the caller must call Finish, even if processing fails or panics.
func (l *InMemoryRateLimiter) Reserve(key string, limit int, duration int64) (RateLimitReservation, bool) {
	var r RateLimitReservation
	ok := l.take(key, limit, duration, &r)
	return r, ok
}

func (l *InMemoryRateLimiter) take(key string, limit int, duration int64, r *RateLimitReservation) bool {
	if limit < 0 {
		return false
	}
	if duration <= 0 {
		return true
	}
	// Historically the first request for a zero-limit key was admitted.
	// Callers where zero means unlimited skip this limiter altogether.
	limit = max(1, limit)
	l.Init(0)
	s := &l.shards[maphash.String(l.seed, key)%uint64(len(l.shards))]
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	w := s.windows[key]
	if w == nil {
		if s.windows == nil {
			s.windows = make(map[string]*rateLimitWindow)
			if l.ttl > 0 && l.activeShards.Add(1) == 1 {
				time.AfterFunc(l.sweepInterval, l.sweep)
			}
		}
		// Own the key only on insertion so short caller-built keys need not escape on hits.
		storedKey := strings.Clone(key)
		w = &rateLimitWindow{
			current:   rateLimitBucket{second: now},
			duration:  duration,
			retention: max(l.ttl, duration),
		}
		s.windows[storedKey] = w
		if l.ttl > 0 {
			s.keys = append(s.keys, storedKey)
		}
	} else {
		// Expire history under the old retention even if the sweep hasn't run.
		if now > w.current.second {
			w.advance(now)
		}
		if w.duration != duration {
			w.duration = duration
			w.retention = max(l.ttl, duration)
			// Recount without rewinding the window if the wall clock moved back.
			w.advance(w.current.second)
		}
	}
	if w.count+w.inFlight >= limit {
		return false
	}
	if r == nil {
		w.record()
	} else {
		w.inFlight++
		*r = RateLimitReservation{shard: s, window: w}
	}
	return true
}

// Finish atomically releases the slot and counts a success at completion time.
func (r *RateLimitReservation) Finish(success bool) {
	if r.shard == nil {
		return
	}
	r.shard.mu.Lock()
	defer r.shard.mu.Unlock()
	w := r.window
	if w == nil {
		return
	}
	r.window = nil
	w.inFlight--
	if success {
		if now := time.Now().Unix(); now > w.current.second {
			w.advance(now)
		}
		w.record()
	}
}
