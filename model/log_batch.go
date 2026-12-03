package model

import (
	"fmt"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
)

const (
	logBatchQueueSize = 10000
	logBatchSize      = 200
	logBatchInterval  = 100 * time.Millisecond
)

var (
	logBatchQueue     = make(chan *Log, logBatchQueueSize)
	logBatchStartOnce sync.Once
	logBatchStop      = make(chan struct{})
	logBatchStopOnce  sync.Once
	logBatchDone      = make(chan struct{})
)

// InitLogBatcher starts the consume-log worker. It is safe to call more than
// once; the worker starts on first use. Non-consume logs stay synchronous.
func InitLogBatcher() {
	if !common.LogBatchEnabled {
		return
	}
	logBatchStartOnce.Do(func() {
		go logBatchLoop()
	})
}

func logBatchLoop() {
	ticker := time.NewTicker(logBatchInterval)
	defer ticker.Stop()
	batch := make([]*Log, 0, logBatchSize)

	flush := func() {
		if len(batch) == 0 {
			return
		}
		flushLogBatch(batch)
		batch = batch[:0]
	}

	for {
		select {
		case log := <-logBatchQueue:
			batch = append(batch, log)
			if len(batch) >= logBatchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-logBatchStop:
			// Drain everything already accepted before exiting.
			for {
				select {
				case log := <-logBatchQueue:
					batch = append(batch, log)
					if len(batch) >= logBatchSize {
						flush()
					}
				default:
					flush()
					close(logBatchDone)
					return
				}
			}
		}
	}
}

// enqueueConsumeLog never blocks the request path on a full queue: it falls
// back to a synchronous insert so a billing log is not silently dropped.
func enqueueConsumeLog(log *Log) error {
	if !common.LogBatchEnabled || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return createLogDirect(log)
	}
	InitLogBatcher()
	ensureLogRequestId(log)
	select {
	case logBatchQueue <- log:
		return nil
	default:
		common.SysError(fmt.Sprintf("log batch queue full, falling back to synchronous insert"))
		return createLogDirect(log)
	}
}

// CloseLogBatch drains the current queue and flushes it. It is best-effort:
// the worker may still be appending, so callers should allow a short grace
// period before process exit.
func CloseLogBatch() {
	if !common.LogBatchEnabled {
		return
	}
	InitLogBatcher()
	logBatchStopOnce.Do(func() { close(logBatchStop) })
	select {
	case <-logBatchDone:
	case <-time.After(time.Second):
		common.SysError(fmt.Sprintf("log batch shutdown timed out"))
	}
}

func flushLogBatch(batch []*Log) {
	if len(batch) == 0 {
		return
	}
	if LOG_DB == nil {
		common.SysError(fmt.Sprintf("log batch flush skipped: log database is not initialized"))
		return
	}
	if err := LOG_DB.Transaction(func(tx *gorm.DB) error {
		return tx.CreateInBatches(batch, len(batch)).Error
	}); err == nil {
		return
	} else {
		common.SysError(fmt.Sprintf("log batch insert failed, retrying per row: %s", err.Error()))
	}
	for _, log := range batch {
		if err := createLogDirect(log); err != nil {
			common.SysError(fmt.Sprintf("failed to record log after batch retry: %s", err.Error()))
		}
	}
}
