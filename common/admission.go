package common

import (
	"context"
	"runtime"
	"sync"
	"time"
)

// Relay admission control.
//
// The gateway used to reject requests with 503 as soon as the sampled CPU
// usage crossed the configured threshold. That trades correctness for
// availability: a burst of traffic turns into a burst of client-visible
// errors even though the gateway could have served the requests a moment
// later.
//
// The gate below turns that hard rejection into back pressure:
//
//   - A bounded number of requests may hold a relay slot at any time.
//   - Requests above the limit wait in a FIFO waiting room instead of failing.
//   - When the CPU is above the pause threshold the gate only trickles new
//     admissions until the CPU falls back under the resume threshold, which
//     keeps hysteresis so the gate does not flap around a single sample.
//   - A per-user slot cap keeps one noisy tenant from occupying the whole
//     waiting room or the whole active set.
//
// The gate never invents capacity: a caller that waits longer than its client
// is willing to wait will still see the client go away, but the gateway itself
// no longer answers 503 for CPU pressure.

const (
	defaultAdmissionMaxConcurrent = 1500
	defaultAdmissionWaitingRoom   = 8192
)

type admissionWaiter struct {
	userID  int
	ready   chan struct{}
	granted bool
}

// AdmissionGate is the process-local relay admission controller. It is
// deliberately not shared across instances: each instance protects its own
// CPU, and the upstream channel limits are enforced separately by the channel
// capacity reservation code.
type AdmissionGate struct {
	mu        sync.Mutex
	active    int
	perUser   map[int]int
	queue     []*admissionWaiter
	wake      chan struct{}
	cpuHigh   bool
	lastCPU   float64
	peakQueue int
	admitted  uint64
	waited    uint64
}

var relayAdmissionGate = &AdmissionGate{
	perUser: make(map[int]int),
	wake:    make(chan struct{}),
}

// AdmissionSnapshot is a point-in-time view of the gate, used by the system
// monitor log line and by tests.
type AdmissionSnapshot struct {
	Active    int
	Queued    int
	MaxActive int
	CPUHigh   bool
	LastCPU   float64
	PeakQueue int
	Admitted  uint64
	Waited    uint64
}

func admissionLimit(cfg PerformanceMonitorConfig) int {
	limit := cfg.AdmissionMaxConcurrent
	if limit <= 0 {
		limit = defaultAdmissionMaxConcurrent
	}
	return limit
}

func admissionWaitingRoom(cfg PerformanceMonitorConfig) int {
	room := cfg.AdmissionWaitingRoom
	if room <= 0 {
		room = defaultAdmissionWaitingRoom
	}
	return room
}

// trickleLimit is the number of in-flight requests allowed while the CPU is
// above the pause threshold. It keeps one or two requests moving so the gate
// can observe a recovery instead of freezing completely.
func trickleLimit() int {
	limit := runtime.NumCPU() * 2
	if limit < 2 {
		limit = 2
	}
	return limit
}

func (g *AdmissionGate) admitLocked(cfg PerformanceMonitorConfig, userID int) bool {
	if !cfg.AdmissionEnabled {
		return true
	}

	limit := admissionLimit(cfg)
	if g.cpuHigh {
		if trickle := trickleLimit(); trickle < limit {
			limit = trickle
		}
	}
	if g.active >= limit {
		return false
	}
	if cfg.AdmissionMaxPerUser > 0 && g.perUser[userID] >= cfg.AdmissionMaxPerUser {
		return false
	}
	return true
}

func (g *AdmissionGate) notifyLocked() {
	close(g.wake)
	g.wake = make(chan struct{})
}

func (g *AdmissionGate) grantLocked(w *admissionWaiter) {
	g.active++
	g.perUser[w.userID]++
	g.admitted++
	w.granted = true
	close(w.ready)
}

func (g *AdmissionGate) dispatchLocked(cfg PerformanceMonitorConfig) {
	if len(g.queue) == 0 {
		return
	}
	remaining := make([]*admissionWaiter, 0, len(g.queue))
	granted := false
	for _, w := range g.queue {
		if g.admitLocked(cfg, w.userID) {
			g.grantLocked(w)
			granted = true
			continue
		}
		remaining = append(remaining, w)
	}
	g.queue = remaining
	if granted {
		g.notifyLocked()
	}
}

// AcquireRelaySlot blocks until the request is allowed to proceed, the caller
// disconnects, or the gate is shut down. The returned release function must be
// called exactly once when the request finishes; it is safe to call multiple
// times.
func AcquireRelaySlot(ctx context.Context, userID int) (func(), error) {
	return relayAdmissionGate.acquire(ctx, userID, GetPerformanceMonitorConfig())
}

func (g *AdmissionGate) acquire(ctx context.Context, userID int, cfg PerformanceMonitorConfig) (func(), error) {
	if !cfg.AdmissionEnabled {
		return func() {}, nil
	}

	room := admissionWaitingRoom(cfg)
	waited := false

	for {
		g.mu.Lock()
		// New arrivals never jump an existing queue, even when a slot happens
		// to be free: the dispatcher hands free slots to the head of the queue.
		if len(g.queue) == 0 && g.admitLocked(cfg, userID) {
			g.active++
			g.perUser[userID]++
			g.admitted++
			if waited {
				g.waited++
			}
			g.mu.Unlock()
			return g.releaseFunc(userID), nil
		}

		if len(g.queue) >= room {
			// Waiting room is full. Park until a slot frees up instead of
			// rejecting: the caller's own timeout decides when to give up.
			wake := g.wake
			g.mu.Unlock()
			waited = true
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-wake:
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}

		w := &admissionWaiter{userID: userID, ready: make(chan struct{})}
		g.queue = append(g.queue, w)
		if len(g.queue) > g.peakQueue {
			g.peakQueue = len(g.queue)
		}
		// A slot may already be free (for example the queue was only blocked
		// by this user's own cap). Let the dispatcher hand out capacity now.
		g.dispatchLocked(cfg)
		g.mu.Unlock()
		waited = true

		select {
		case <-w.ready:
			// The dispatcher already counted this request as active.
			return g.releaseFunc(userID), nil
		case <-ctx.Done():
			g.cancel(w)
			return nil, ctx.Err()
		}
	}
}

func (g *AdmissionGate) releaseFunc(userID int) func() {
	var once sync.Once
	return func() {
		once.Do(func() { g.release(userID) })
	}
}

func (g *AdmissionGate) release(userID int) {
	g.mu.Lock()
	if g.active > 0 {
		g.active--
	}
	if g.perUser[userID] > 1 {
		g.perUser[userID]--
	} else {
		delete(g.perUser, userID)
	}
	g.dispatchLocked(GetPerformanceMonitorConfig())
	g.mu.Unlock()
}

func (g *AdmissionGate) cancel(w *admissionWaiter) {
	g.mu.Lock()
	if w.granted {
		// Cancelled after being granted; hand the slot to the next waiter.
		if g.active > 0 {
			g.active--
		}
		if g.perUser[w.userID] > 1 {
			g.perUser[w.userID]--
		} else {
			delete(g.perUser, w.userID)
		}
		g.dispatchLocked(GetPerformanceMonitorConfig())
	} else {
		for i, q := range g.queue {
			if q == w {
				g.queue = append(g.queue[:i], g.queue[i+1:]...)
				break
			}
		}
		g.notifyLocked()
	}
	g.mu.Unlock()
}

// UpdateAdmissionCPU feeds a new CPU sample into the gate and applies the
// pause/resume hysteresis. It also runs the dispatcher, which lets queued
// requests through once the CPU has recovered.
func UpdateAdmissionCPU(usage float64) {
	cfg := GetPerformanceMonitorConfig()
	g := relayAdmissionGate

	g.mu.Lock()
	defer g.mu.Unlock()

	g.lastCPU = usage

	pause := cfg.CPUThreshold
	if pause <= 0 {
		pause = 90
	}
	resume := cfg.CPUResumeThreshold
	if resume <= 0 || resume >= pause {
		resume = pause - 10
	}

	switch {
	case !g.cpuHigh && usage >= float64(pause):
		g.cpuHigh = true
	case g.cpuHigh && usage <= float64(resume):
		g.cpuHigh = false
	}

	// Always dispatch: this is also the recovery path when no release happens.
	g.dispatchLocked(cfg)
}

// RefreshAdmissionGate re-evaluates queued waiters after a settings change.
func RefreshAdmissionGate() {
	cfg := GetPerformanceMonitorConfig()
	g := relayAdmissionGate
	g.mu.Lock()
	g.dispatchLocked(cfg)
	g.mu.Unlock()
}

// GetAdmissionStats returns a snapshot for logging and diagnostics.
func GetAdmissionStats() AdmissionSnapshot {
	cfg := GetPerformanceMonitorConfig()
	g := relayAdmissionGate
	g.mu.Lock()
	defer g.mu.Unlock()
	return AdmissionSnapshot{
		Active:    g.active,
		Queued:    len(g.queue),
		MaxActive: admissionLimit(cfg),
		CPUHigh:   g.cpuHigh,
		LastCPU:   g.lastCPU,
		PeakQueue: g.peakQueue,
		Admitted:  g.admitted,
		Waited:    g.waited,
	}
}
