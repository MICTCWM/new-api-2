package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// Admission and sealing share one lock. Only shutdown allocates a channel.
type drainGroup struct {
	mu      sync.Mutex
	active  int
	drained chan struct{}
}

func (g *drainGroup) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.drained != nil {
		return false
	}
	g.active++
	return true
}

func (g *drainGroup) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active--
	if g.active == 0 && g.drained != nil {
		close(g.drained)
	}
}

func (g *drainGroup) seal() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.drained == nil {
		g.drained = make(chan struct{})
		if g.active == 0 {
			close(g.drained)
		}
	}
	return g.drained
}

type HTTPServer struct {
	*http.Server
	handlers   drainGroup
	cancel     context.CancelFunc
	closeQuota func() error
	closeLogs  func() error
	closeDB    func() error
}

func NewHTTPServer(addr string, handler http.Handler) *HTTPServer {
	base, cancel := context.WithCancel(context.Background())
	s := &HTTPServer{
		Server:     &http.Server{Addr: addr, BaseContext: func(net.Listener) context.Context { return base }},
		cancel:     cancel,
		closeQuota: model.CloseBatchUpdater,
		closeLogs:  model.CloseLogBatch,
		closeDB:    model.CloseDB,
	}
	s.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.handlers.enter() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		defer s.handlers.leave()
		handler.ServeHTTP(w, r)
	})
	return s
}

// ShutdownAndDrain is called once at process exit. A driver may ignore context
// cancellation in COMMIT or Close. Only the drain goroutine may close the DB.
func (s *HTTPServer) ShutdownAndDrain(httpGrace time.Duration) error {
	total := max(httpGrace, 0) + time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), total)
	defer cancel()
	handlers := s.handlers.seal()
	done := make(chan error, 1)
	go func() { done <- s.drain(ctx, httpGrace, handlers) }()
	select {
	case err := <-done:
		if ctx.Err() == nil {
			return err
		}
	case <-ctx.Done():
	}
	select {
	case <-handlers:
		return fmt.Errorf("shutdown exceeded %s; refunds, quota updates, logs or database close may be incomplete: %w", total, ctx.Err())
	default:
		return fmt.Errorf("shutdown exceeded %s with HTTP handlers still running; skipping refund, quota and log drains and database close: %w", total, ctx.Err())
	}
}

func (s *HTTPServer) drain(ctx context.Context, httpGrace time.Duration, handlers <-chan struct{}) error {
	grace, cancel := context.WithTimeout(ctx, httpGrace)
	err := s.Shutdown(grace)
	cancel()
	// Shutdown skips hijacked connections and Close does not join handlers.
	s.cancel()
	var failures error
	if err != nil {
		common.SysError(fmt.Sprintf("forcing HTTP connections closed: %v", err))
		if closeErr := s.Close(); closeErr != nil {
			failures = fmt.Errorf("close HTTP connections: %w", closeErr)
		}
	}

	// Cancelled handlers can still submit refunds from their defers.
	warn := time.After(10 * time.Second)
waitHandlers:
	for {
		select {
		case <-handlers:
			break waitHandlers
		case <-warn:
			common.SysError("HTTP handlers still running 10s after cancellation; continuing to wait before draining refunds")
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	// Only handlers can register new import refreshes.
	WaitCommandGoImportRefreshes()
	if !WaitSystemTaskHandlers(30 * time.Second) {
		failures = errors.Join(failures, errors.New("system task handlers still running after 30s"))
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// Join all accepted refunds before sealing wallet/token updates.
	WaitBillingRefunds()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := s.closeQuota(); err != nil {
		failures = errors.Join(failures, fmt.Errorf("drain quota updates: %w", err))
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := s.closeLogs(); err != nil {
		failures = errors.Join(failures, fmt.Errorf("drain consume logs: %w", err))
	}
	if failures != nil {
		return fmt.Errorf("skipping database close: %w", failures)
	}
	if common.DataExportEnabled && ctx.Err() == nil {
		model.SaveQuotaDataCache()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := s.closeDB(); err != nil {
		return fmt.Errorf("close database: %w", err)
	}
	return nil
}
