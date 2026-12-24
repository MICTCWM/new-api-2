package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

const (
	logBatchQueueSize    = 10000
	logBatchSize         = 200
	logBatchInterval     = 100 * time.Millisecond
	logBatchWriteTimeout = 5 * time.Second
	logBatchDrainTimeout = 15 * time.Second
)

var (
	consumeLogs       = &logBatcher{queueSize: logBatchQueueSize}
	errLogBatchClosed = errors.New("consume log batcher is closed")
)

type logBatcher struct {
	// Admission (including fallback registration) and closing the queue must
	// be mutually exclusive. Never hold mu across logging or database I/O.
	mu            sync.Mutex
	queueSize     int
	queue         chan *Log
	closed        bool
	drainDeadline time.Time
	nextWarning   time.Time
	fallbacks     sync.WaitGroup
	done          chan struct{}
}

func (b *logBatcher) currentDrainDeadline() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.drainDeadline
}

func logBatchingEnabled() bool {
	return common.LogBatchEnabled && !common.UsingLogDatabase(common.DatabaseTypeClickHouse)
}

// InitLogBatcher is optional; the first consume log also starts the worker.
func InitLogBatcher() {
	if !logBatchingEnabled() {
		return
	}
	b := consumeLogs
	b.mu.Lock()
	b.startLocked()
	b.mu.Unlock()
}

func (b *logBatcher) startLocked() {
	if b.queue == nil && !b.closed {
		b.queue = make(chan *Log, b.queueSize)
		b.done = make(chan struct{})
		go b.run()
	}
}

// A successful send transfers ownership of log to the worker.
func enqueueConsumeLog(log *Log) error {
	if !logBatchingEnabled() || LOG_DB == nil {
		return createLogDirect(log)
	}
	ensureLogRequestId(log)
	b := consumeLogs
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return errLogBatchClosed
	}
	b.startLocked()
	select {
	case b.queue <- log:
		b.mu.Unlock()
		return nil
	default:
	}

	b.fallbacks.Add(1)
	now := time.Now()
	warn := !now.Before(b.nextWarning)
	if warn {
		b.nextWarning = now.Add(time.Second)
	}
	b.mu.Unlock()
	defer b.fallbacks.Done()
	if warn {
		common.SysError("log batch queue full, falling back to synchronous insert")
	}
	ctx, cancel := context.WithDeadline(context.Background(), now.Add(logBatchWriteTimeout))
	defer cancel()
	return LOG_DB.WithContext(ctx).Create(log).Error
}

// CloseLogBatch permanently stops admission and joins the worker and fallbacks.
// On timeout a driver may still be in COMMIT; callers must leave the DB open.
func CloseLogBatch() error {
	b := consumeLogs
	b.mu.Lock()
	if !b.closed {
		b.closed = true
		b.drainDeadline = time.Now().Add(logBatchDrainTimeout)
		if b.queue != nil {
			close(b.queue)
		}
	}
	done, deadline := b.done, b.drainDeadline
	b.mu.Unlock()
	if done == nil {
		return nil
	}
	if remaining := time.Until(deadline); remaining > 0 {
		select {
		case <-done:
			return nil
		case <-time.After(remaining):
		}
	}
	// A later Close can observe completion even after the shared deadline.
	select {
	case <-done:
		return nil
	default:
		return fmt.Errorf("consume log batcher still active: %w", context.DeadlineExceeded)
	}
}

func (b *logBatcher) run() {
	batch := make([]*Log, 0, logBatchSize)
	timer := time.NewTimer(logBatchInterval)
	timer.Stop()
	for first := range b.queue {
		batch = append(batch, first)
		timer.Reset(logBatchInterval)
	collect:
		for len(batch) < logBatchSize {
			select {
			case log, ok := <-b.queue:
				if !ok {
					break collect
				}
				batch = append(batch, log)
			case <-timer.C:
				break collect
			}
		}
		timer.Stop()
		flushLogBatch(batch)
		clear(batch)
		batch = batch[:0]
	}
	// Closing the queue also seals fallback registration under mu.
	b.fallbacks.Wait()
	close(b.done)
}

func flushLogBatch(batch []*Log) {
	if len(batch) == 0 {
		return
	}
	if LOG_DB == nil {
		common.SysError("log batch flush skipped: log database is not initialized")
		return
	}
	// All queued batches and their per-row retries share the drain deadline.
	deadline := time.Now().Add(logBatchWriteTimeout)
	if drain := consumeLogs.currentDrainDeadline(); !drain.IsZero() {
		deadline = drain
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	if ctx.Err() != nil {
		common.SysError(fmt.Sprintf("log batch drain deadline exceeded, skipping batch (rows=%d first_request_id=%q)", len(batch), batch[0].RequestId))
		return
	}
	db := LOG_DB.WithContext(ctx)
	// GORM fills auto IDs before commit. A rollback releases them for reuse.
	originalIDs := make([]int, 0, logBatchSize)
	for _, log := range batch {
		originalIDs = append(originalIDs, log.Id)
	}
	var started, inserted bool
	insert := func(tx *gorm.DB) error {
		started = true
		err := tx.Create(batch).Error
		inserted = err == nil
		return err
	}
	err := db.Transaction(insert)
	if err != nil {
		// Shutdown may have started during COMMIT. Use the remaining drain time for retries.
		drain := consumeLogs.currentDrainDeadline()
		if drain.After(deadline) && time.Now().Before(drain) {
			ctx, cancel = context.WithDeadline(context.Background(), drain)
			defer cancel()
			db = LOG_DB.WithContext(ctx)
			// Only a pool timeout before BEGIN permits retrying the whole batch.
			if !started && errors.Is(err, context.DeadlineExceeded) {
				err = db.Transaction(insert)
			}
		}
	}
	if err == nil {
		return
	}
	if inserted && !logBatchCommitRolledBack(err) {
		// COMMIT may have succeeded even when its acknowledgement was lost.
		common.SysError(fmt.Sprintf("log batch commit outcome unknown, skipping replay (rows=%d first_request_id=%q): %v", len(batch), batch[0].RequestId, sanitizeDBError(err)))
		return
	}
	if ctx.Err() == nil {
		common.SysError(fmt.Sprintf("log batch transaction failed, retrying per row (rows=%d): %v", len(batch), sanitizeDBError(err)))
	}
	for i, log := range batch {
		if err := ctx.Err(); err != nil {
			common.SysError(fmt.Sprintf("log batch retries stopped (remaining=%d first_request_id=%q): %v", len(batch)-i, log.RequestId, err))
			return
		}
		log.Id = originalIDs[i]
		ensureLogRequestId(log)
		if err := db.Create(log).Error; err != nil {
			common.SysError(fmt.Sprintf("failed to record log after batch retry (request_id=%q): %v", log.RequestId, sanitizeDBError(err)))
		}
	}
}

func logBatchCommitRolledBack(err error) bool {
	if errors.Is(err, pgx.ErrTxCommitRollback) {
		return true
	}
	// SQLSTATE class 40 also includes 40003 (statement completion unknown).
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		code := state.SQLState()
		switch code {
		case "40000", "40001", "40002", "40P01":
			return true
		}
		// PostgreSQL can reject deferred integrity constraints at COMMIT.
		_, postgres := state.(*pgconn.PgError)
		return postgres && len(code) == 5 && strings.HasPrefix(code, "23")
	}
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && string(mysqlErr.SQLState[:]) == "40001"
}
