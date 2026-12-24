package model

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

const (
	batchUser    = "user"
	batchToken   = "token"
	batchChannel = "channel"

	quotaBatchSize         = 64
	quotaBatchShardLimit   = 16 * 1024
	quotaBatchWriteTimeout = 5 * time.Second
	quotaBatchRetryTimeout = time.Second
	quotaBatchDrainTimeout = 15 * time.Second
)

var (
	quotaUpdates      = &batchUpdater{}
	errBatchClosed    = errors.New("quota batch updater is closed")
	errBatchOverflow  = errors.New("quota batch delta overflow")
	errBatchUncertain = errors.New("quota batch outcome uncertain, reconcile manually")
)

// MyISAM can acknowledge ROLLBACK while retaining part of a batch. Check every
// writer node after migrations, before accepting any batched deltas.
func checkQuotaBatchStorage(db *gorm.DB) error {
	if !common.BatchUpdateEnabled || !common.UsingMainDatabase(common.DatabaseTypeMySQL) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), quotaBatchWriteTimeout)
	defer cancel()
	tables := []string{"users", "tokens", "channels"}
	var count int64
	err := db.WithContext(ctx).Table("information_schema.TABLES").
		Where("TABLE_SCHEMA = DATABASE() AND TABLE_NAME IN ? AND ENGINE = ?", tables, "InnoDB").
		Distinct("TABLE_NAME").Count(&count).Error
	if err != nil {
		return fmt.Errorf("check quota batch storage engines: %w", err)
	}
	if count != int64(len(tables)) {
		return errors.New("quota batching requires InnoDB for users, tokens and channels")
	}
	return nil
}

type batchKey struct {
	target string
	id     int
}

type quotaDelta struct {
	quota, used, requests int
}

type batchRow struct {
	batchKey
	quotaDelta
	failures int // zero batches normally; failed rows retry individually
}

type batchShard struct {
	mu             sync.Mutex
	pending, spare map[batchKey]quotaDelta
	inFlight       int // includes retry slots until the next flush completes
}

type batchUpdater struct {
	shards     [16]batchShard
	closed     atomic.Bool
	lifecycle  sync.Mutex
	stop, done chan struct{}
	writers    sync.WaitGroup // ticker and full-shard synchronous writes
	workerErr  error
	closeErr   error

	flushMu sync.Mutex
	retry   []batchRow
}

func InitBatchUpdater() {
	b := quotaUpdates
	b.lifecycle.Lock()
	defer b.lifecycle.Unlock()
	if b.closed.Load() || b.stop != nil {
		return
	}
	interval := common.BatchUpdateInterval
	if interval <= 0 || int64(interval) > math.MaxInt64/int64(time.Second) {
		common.SysError("invalid batch update interval, using 5s")
		interval = 5
	}
	b.stop = make(chan struct{})
	b.writers.Go(func() {
		ticker := time.NewTicker(time.Duration(interval) * time.Second)
		defer ticker.Stop()
		for !b.closed.Load() {
			select {
			case <-b.stop:
				return
			case <-ticker.C:
				if err := batchUpdate(); err != nil {
					common.SysError(err.Error())
					// Unknown outcomes leave the queue permanently. Preserve the
					// first one for Close even if the next flush succeeds.
					if b.workerErr == nil && errors.Is(err, errBatchUncertain) {
						b.workerErr = err
					}
				}
			}
		}
	})
}

// CloseBatchUpdater seals admission and publishes one result for all callers.
// A driver may outlive the deadline in COMMIT; leave the DB open on timeout.
func CloseBatchUpdater() error {
	b := quotaUpdates
	b.lifecycle.Lock()
	if b.closed.Swap(true) {
		b.lifecycle.Unlock()
		<-b.done
		return b.closeErr
	}
	b.done = make(chan struct{})
	if b.stop != nil {
		close(b.stop)
	}
	b.lifecycle.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), quotaBatchDrainTimeout)
	defer cancel()
	drained := make(chan error)
	go func() {
		b.writers.Wait()
		err := errors.Join(b.workerErr, b.flush(ctx, true))
		select {
		case drained <- err:
		case <-ctx.Done():
			if err != nil {
				common.SysError(err.Error())
			}
		}
	}()
	select {
	case b.closeErr = <-drained:
	case <-ctx.Done():
		b.closeErr = fmt.Errorf("quota batch drain incomplete, leave database open: %w", ctx.Err())
	}
	close(b.done)
	return b.closeErr
}

func deltaOverflows(a, b int) bool {
	return b > 0 && a > math.MaxInt-b || b < 0 && a < math.MinInt-b
}

func (d *quotaDelta) merge(other quotaDelta) bool {
	if deltaOverflows(d.quota, other.quota) || deltaOverflows(d.used, other.used) || deltaOverflows(d.requests, other.requests) {
		return false
	}
	d.quota += other.quota
	d.used += other.used
	d.requests += other.requests
	return true
}

func enqueueQuota(target string, id int, delta quotaDelta) error {
	b := quotaUpdates
	s := &b.shards[uint(id)%uint(len(b.shards))]
	key := batchKey{target, id}
	s.mu.Lock()
	total, exists := s.pending[key]
	if !exists && len(s.pending)+s.inFlight >= quotaBatchShardLimit {
		s.mu.Unlock()
		// Register with Close before doing I/O. Only this delta is written;
		// the caller owns its result and it never enters the retry queue.
		b.lifecycle.Lock()
		if b.closed.Load() {
			b.lifecycle.Unlock()
			return errBatchClosed
		}
		b.writers.Add(1)
		b.lifecycle.Unlock()
		defer b.writers.Done()
		f := quotaFlush{ctx: context.Background()}
		f.write([]batchRow{{batchKey: key, quotaDelta: delta}})
		return errors.Join(f.uncertain, f.failure)
	}
	defer s.mu.Unlock()
	if b.closed.Load() {
		return errBatchClosed
	}
	if s.pending == nil {
		s.pending = make(map[batchKey]quotaDelta)
	}
	if !total.merge(delta) {
		return errBatchOverflow
	}
	s.pending[key] = total
	return nil
}

func batchUpdate() error {
	ctx, cancel := context.WithTimeout(context.Background(), quotaBatchWriteTimeout)
	defer cancel()
	return quotaUpdates.flush(ctx, false)
}

func (b *batchUpdater) flush(ctx context.Context, final bool) error {
	b.flushMu.Lock()
	defer b.flushMu.Unlock()
	if !final && b.closed.Load() {
		return nil
	}

	rows := b.retry
	for i := range b.shards {
		s := &b.shards[i]
		s.mu.Lock()
		if len(s.pending) == 0 {
			s.mu.Unlock()
			continue
		}
		s.inFlight += len(s.pending)
		s.pending, s.spare = s.spare, s.pending
		s.mu.Unlock()
		for key, delta := range s.spare {
			// Even a fully refunded token needs its access time updated.
			if key.target == batchToken || delta != (quotaDelta{}) {
				rows = append(rows, batchRow{batchKey: key, quotaDelta: delta})
			}
		}
		clear(s.spare)
	}
	slices.SortFunc(rows, func(a, b batchRow) int {
		return cmp.Or(cmp.Compare(a.target, b.target), cmp.Compare(a.id, b.id))
	})
	if len(b.retry) > 0 {
		// Keep new deltas for a failing key isolated alongside its retries.
		for i := 1; i < len(rows); i++ {
			if rows[i-1].batchKey == rows[i].batchKey {
				failures := max(1, rows[i-1].failures, rows[i].failures)
				rows[i-1].failures, rows[i].failures = failures, failures
			}
		}
		// Normal batches first, then give skipped rows a turn before repeat failures.
		slices.SortStableFunc(rows, func(a, b batchRow) int {
			return cmp.Compare(a.failures, b.failures)
		})
	}

	f := quotaFlush{ctx: ctx}
	f.run(rows)
	if final && len(f.pending) > 0 && ctx.Err() == nil {
		// Only confirmed rollbacks and unattempted rows get one last pass.
		f.run(f.pending)
	}
	b.retry = f.pending
	var counts [len(b.shards)]int
	for _, row := range b.retry {
		counts[uint(row.id)%uint(len(counts))]++
	}
	for i := range b.shards {
		s := &b.shards[i]
		s.mu.Lock()
		s.inFlight = counts[i]
		s.mu.Unlock()
	}
	if len(f.pending) == 0 {
		return f.uncertain
	}
	if err := ctx.Err(); err != nil && !errors.Is(f.failure, err) {
		f.failure = errors.Join(f.failure, err)
	}
	if final {
		// Bound the size of each diagnostic even when the database was down.
		first := f.pending[:min(len(f.pending), quotaBatchSize)]
		for chunk := range slices.Chunk(f.pending[len(first):], quotaBatchSize) {
			common.SysError(fmt.Sprintf("quota batch final write failed, reconcile manually %+v", chunk))
		}
		return errors.Join(f.uncertain, fmt.Errorf("quota batch final write failed (%d rows), reconcile manually %+v: %w", len(f.pending), first, f.failure))
	}
	return errors.Join(f.uncertain, fmt.Errorf("quota batch pending (%d rows): %w", len(f.pending), f.failure))
}

type quotaFlush struct {
	ctx                context.Context
	pending            []batchRow
	failure, uncertain error
}

func (f *quotaFlush) run(rows []batchRow) {
	f.pending, f.failure = rows[:0], nil
	for len(rows) > 0 {
		if err := f.ctx.Err(); err != nil {
			f.retain(rows, err)
			return
		}
		row := rows[0]
		if row.failures == 0 {
			n := 1
			for n < len(rows) && n < quotaBatchSize && rows[n].failures == 0 {
				n++
			}
			f.write(rows[:n])
			rows = rows[n:]
			continue
		}
		if row.target == batchUser {
			for _, field := range [...]quotaDelta{{quota: row.quota}, {used: row.used}, {requests: row.requests}} {
				if field != (quotaDelta{}) {
					row.quotaDelta = field
					f.write([]batchRow{row})
				}
			}
		} else {
			// Token remain/used/access time are one indivisible adjustment.
			f.write(rows[:1])
		}
		rows = rows[1:]
	}
}

func (f *quotaFlush) write(rows []batchRow) {
	if err := f.ctx.Err(); err != nil {
		f.retain(rows, err)
		return
	}
	timeout := quotaBatchWriteTimeout
	if rows[0].failures > 0 {
		timeout = quotaBatchRetryTimeout
	}
	ctx, cancel := context.WithTimeout(f.ctx, timeout)
	defer cancel()
	tx := DB.Session(&gorm.Session{Context: ctx, SkipDefaultTransaction: true, NewDB: true}).Begin()
	if tx.Error != nil {
		// No statements ran: keep the original batching for the next pass.
		f.retain(rows, tx.Error)
		return
	}
	uncertain, err := writeQuotaBatch(tx, rows)
	if err == nil {
		return
	}
	if uncertain > 0 {
		failure := fmt.Errorf("%w %+v: %w", errBatchUncertain, rows[:uncertain], err)
		if f.uncertain == nil {
			f.uncertain = failure
		} else {
			common.SysError(failure.Error())
		}
		rows = rows[uncertain:]
	}
	for i := range rows {
		rows[i].failures++
	}
	f.retain(rows, err)
}

// Compact only unresolved fields. A compacted user is always retried by
// column, so a failed counter never joins the next wallet UPDATE. Split
// writes touch disjoint fields and consume at most one slot per input row.
func (f *quotaFlush) retain(rows []batchRow, err error) {
	if f.failure == nil && len(rows) > 0 {
		f.failure = err
	}
	for _, row := range rows {
		last := len(f.pending) - 1
		if last >= 0 && f.pending[last].batchKey == row.batchKey && f.pending[last].merge(row.quotaDelta) {
			f.pending[last].failures = max(f.pending[last].failures, row.failures)
			continue
		}
		f.pending = append(f.pending, row)
	}
}

// uncertain is the length of the prefix that might have been applied. Never
// replay it, but retain the untouched suffix even if ROLLBACK itself failed.
func writeQuotaBatch(tx *gorm.DB, rows []batchRow) (uncertain int, err error) {
	ctx := tx.Statement.Context
	for i, row := range rows {
		err := row.apply(tx)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			err = fmt.Errorf("%s id=%d: %w", row.target, row.id, err)
			rollbackErr := tx.Rollback().Error
			// Before COMMIT, database/sql may already have rolled back
			// the transaction in response to its BeginTx context expiring.
			if rollbackErr != nil && !(ctx.Err() != nil && errors.Is(rollbackErr, sql.ErrTxDone)) {
				return i + 1, errors.Join(err, rollbackErr)
			}
			return 0, err
		}
	}
	err = tx.Commit().Error
	// This is the only Commit. Only database/sql's exact sentinel with a
	// canceled BeginTx context proves auto-rollback, never a driver timeout.
	if err == sql.ErrTxDone && ctx.Err() != nil {
		return 0, errors.Join(ctx.Err(), err)
	}
	if err != nil && !logBatchCommitRolledBack(err) {
		return len(rows), err
	}
	return 0, err
}

func (row batchRow) apply(tx *gorm.DB) error {
	// SQLite promotes overflowing integers to REAL instead of raising an error.
	sqlite := common.UsingMainDatabase(common.DatabaseTypeSQLite)
	var result *gorm.DB
	switch row.target {
	case batchUser:
		updates := make(map[string]any, 3)
		if row.quota != 0 {
			updates["quota"] = gorm.Expr("quota + ?", row.quota)
			if sqlite {
				tx = tx.Where("typeof(quota + ?) = 'integer'", row.quota)
			}
		}
		if row.used != 0 {
			updates["used_quota"] = gorm.Expr("used_quota + ?", row.used)
			if sqlite {
				tx = tx.Where("typeof(used_quota + ?) = 'integer'", row.used)
			}
		}
		if row.requests != 0 {
			updates["request_count"] = gorm.Expr("request_count + ?", row.requests)
			if sqlite {
				tx = tx.Where("typeof(request_count + ?) = 'integer'", row.requests)
			}
		}
		result = tx.Model(&User{}).Where("id = ?", row.id).Updates(updates)
	case batchToken:
		if sqlite {
			tx = tx.Where("typeof(remain_quota + ?) = 'integer' AND typeof(used_quota - ?) = 'integer'", row.quota, row.quota)
		}
		result = updateTokenQuota(tx, row.id, row.quota)
	case batchChannel:
		if sqlite {
			tx = tx.Where("typeof(used_quota + ?) = 'integer'", row.used)
		}
		result = updateChannelUsedQuota(tx, row.id, row.used)
	default:
		return errors.New("unknown quota batch target")
	}
	// MySQL can report zero changed rows for an access in the same second.
	if result.Error == nil && result.RowsAffected == 0 && row.quotaDelta != (quotaDelta{}) {
		return errors.New("quota row missing or arithmetic overflow")
	}
	return result.Error
}

func RecordExist(err error) (bool, error) {
	if err == nil {
		return true, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return false, err
}

func shouldUpdateRedis(fromDB bool, err error) bool {
	return common.RedisEnabled && fromDB && err == nil
}
