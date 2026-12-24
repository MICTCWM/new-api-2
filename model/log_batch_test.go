package model

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"

	sqlitedriver "github.com/glebarez/go-sqlite"
	"github.com/glebarez/sqlite"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// Intercept the next COMMIT below database/sql, after Tx.Commit has stopped
// watching the transaction context. Subsequent per-row retries use SQLite.
type logBatchCommitConnector struct {
	nextCommit func(driver.Tx) error
}

func (*logBatchCommitConnector) Driver() driver.Driver { return &sqlitedriver.Driver{} }

func (c *logBatchCommitConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(":memory:")
	if err != nil {
		return nil, err
	}
	return &logBatchCommitConn{conn, c}, nil
}

type logBatchCommitConn struct {
	driver.Conn
	*logBatchCommitConnector
}

func (c *logBatchCommitConn) Begin() (driver.Tx, error) {
	tx, err := c.Conn.Begin()
	if err != nil || c.nextCommit == nil {
		return tx, err
	}
	batch := &logBatchDriverTx{tx, c.nextCommit}
	c.nextCommit = nil
	return batch, nil
}

type logBatchDriverTx struct {
	driver.Tx
	commit func(driver.Tx) error
}

func (tx *logBatchDriverTx) Commit() error { return tx.commit(tx.Tx) }

func setupLogBatchTest(t *testing.T, queueSize int) *gorm.DB {
	t.Helper()
	return setupLogBatchDB(t, queueSize, sqlite.Open(":memory:"))
}

func setupLogBatchDB(t *testing.T, queueSize int, dialector gorm.Dialector) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(dialector, &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { assert.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&Log{}))

	oldDB, oldBatch := LOG_DB, consumeLogs
	oldEnabled, oldType := common.LogBatchEnabled, common.LogDatabaseType()
	LOG_DB, consumeLogs = db, &logBatcher{queueSize: queueSize}
	common.LogBatchEnabled = true
	common.SetLogDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		assert.NoError(t, CloseLogBatch())
		LOG_DB, consumeLogs = oldDB, oldBatch
		common.LogBatchEnabled = oldEnabled
		common.SetLogDatabaseType(oldType)
	})
	return db
}

func TestFlushLogBatchSizeAndDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := setupLogBatchTest(t, logBatchQueueSize)
		writes := make(chan int64, 2)
		require.NoError(t, db.Callback().Create().After("gorm:create").Register("test:batch_sizes", func(tx *gorm.DB) {
			writes <- tx.RowsAffected
		}))
		InitLogBatcher()
		InitLogBatcher()
		for i := range 200 {
			require.NoError(t, enqueueConsumeLog(&Log{Type: LogTypeConsume, RequestId: strconv.Itoa(i)}))
		}
		synctest.Wait()
		require.Len(t, writes, 1)
		assert.EqualValues(t, 200, <-writes)

		content := strings.Repeat("原始消费记录\n", 1024)
		const other = `{"detail": "保留原文"}`
		require.NoError(t, enqueueConsumeLog(&Log{Type: LogTypeConsume, RequestId: "client", UpstreamRequestId: "upstream", Content: content, Other: other}))
		<-time.After(50 * time.Millisecond)
		generated := &Log{Type: LogTypeConsume}
		require.NoError(t, enqueueConsumeLog(generated))
		synctest.Wait()
		assert.Empty(t, writes)
		<-time.After(50 * time.Millisecond)
		synctest.Wait()
		require.Len(t, writes, 1)
		assert.EqualValues(t, 2, <-writes)

		var rows []Log
		require.NoError(t, db.Order("id").Find(&rows).Error)
		require.Len(t, rows, 202)
		assert.Equal(t, content, rows[200].Content)
		assert.Equal(t, other, rows[200].Other)
		assert.Equal(t, "client", rows[200].RequestId)
		assert.Equal(t, "upstream", rows[200].UpstreamRequestId)
		assert.NotEmpty(t, rows[201].RequestId)
		assert.Equal(t, generated.RequestId, rows[201].RequestId)
	})
}

func TestCloseLogBatchConcurrentAdmissionAndDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := setupLogBatchTest(t, logBatchQueueSize)
		running, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		require.NoError(t, db.Callback().Create().After("gorm:create").Register("test:block_commit", func(tx *gorm.DB) {
			if rows, ok := tx.Statement.Dest.([]*Log); ok && rows[0].RequestId == "running" {
				close(running)
				<-release
			}
		}))
		require.NoError(t, enqueueConsumeLog(&Log{RequestId: "running"}))
		<-running
		require.NoError(t, enqueueConsumeLog(&Log{RequestId: "queued"}))

		start, closed := make(chan struct{}), make(chan error, 2)
		var results [4]error
		for i := range results {
			go func() {
				<-start
				results[i] = enqueueConsumeLog(&Log{RequestId: strconv.Itoa(i)})
			}()
		}
		for range 2 {
			go func() {
				<-start
				closed <- CloseLogBatch()
			}()
		}
		close(start)
		synctest.Wait()
		assert.ErrorIs(t, enqueueConsumeLog(&Log{RequestId: "late"}), errLogBatchClosed)
		<-time.After(2 * time.Second)
		synctest.Wait()
		assert.Empty(t, closed)
		release <- struct{}{}
		require.NoError(t, <-closed)
		require.NoError(t, <-closed)
		InitLogBatcher()
		assert.ErrorIs(t, enqueueConsumeLog(&Log{RequestId: "after"}), errLogBatchClosed)
		require.NoError(t, CloseLogBatch())

		want := []string{"running", "queued"}
		for i, err := range results {
			if err == nil {
				want = append(want, strconv.Itoa(i))
			} else {
				assert.ErrorIs(t, err, errLogBatchClosed)
			}
		}
		var got []string
		require.NoError(t, db.Model(&Log{}).Pluck("request_id", &got).Error)
		assert.ElementsMatch(t, want, got)
	})
}

func TestEnqueueConsumeLogFullQueueWaitsForFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := setupLogBatchTest(t, 1)
		// Occupy the only connection so the worker cannot drain a second log.
		hold := db.Begin()
		require.NoError(t, hold.Error)
		defer hold.Rollback()
		entered, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		failure := errors.New("synchronous insert failed")
		require.NoError(t, db.Callback().Create().Before("gorm:begin_transaction").Register("test:block_direct", func(tx *gorm.DB) {
			if row, ok := tx.Statement.Dest.(*Log); ok {
				if row.Content == "bad" {
					tx.AddError(failure)
					return
				}
				close(entered)
				<-release
			}
		}))
		require.NoError(t, enqueueConsumeLog(&Log{Content: "running"}))
		<-time.After(logBatchInterval)
		synctest.Wait()
		require.NoError(t, enqueueConsumeLog(&Log{Content: "queued"}))
		fallback := make(chan error, 1)
		go func() { fallback <- enqueueConsumeLog(&Log{Content: "full", RequestId: "sync"}) }()
		<-entered
		assert.ErrorIs(t, enqueueConsumeLog(&Log{Content: "bad"}), failure)
		closed := make(chan error, 1)
		go func() { closed <- CloseLogBatch() }()
		require.NoError(t, hold.Rollback().Error)
		synctest.Wait()
		var count int64
		require.NoError(t, db.Model(&Log{}).Count(&count).Error)
		assert.EqualValues(t, 2, count)
		assert.Empty(t, fallback)
		assert.Empty(t, closed, "close must wait even after the worker has drained the queue")
		release <- struct{}{}
		require.NoError(t, <-fallback)
		require.NoError(t, <-closed)
		var rows []Log
		require.NoError(t, db.Order("id").Find(&rows).Error)
		require.Len(t, rows, 3)
		assert.Equal(t, "full", rows[2].Content)
		assert.Equal(t, "sync", rows[2].RequestId)
	})
}

func TestCloseLogBatchConnectionRecovers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		inFlight bool
		waits    int64
	}{
		{"queued at shutdown", false, 1},
		{"awaiting connection at shutdown", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db := setupLogBatchTest(t, 2)
				pool, err := db.DB()
				require.NoError(t, err)
				hold := db.Begin()
				require.NoError(t, hold.Error)
				defer hold.Rollback()
				var writes []int64
				require.NoError(t, db.Callback().Create().After("gorm:create").Register("test:batch_sizes", func(tx *gorm.DB) {
					writes = append(writes, tx.RowsAffected)
				}))
				require.NoError(t, enqueueConsumeLog(&Log{RequestId: "one"}))
				require.NoError(t, enqueueConsumeLog(&Log{RequestId: "two"}))
				if tc.inFlight {
					<-time.After(logBatchInterval)
					synctest.Wait()
					require.EqualValues(t, 1, pool.Stats().WaitCount)
				}
				closed := make(chan error, 1)
				go func() { closed <- CloseLogBatch() }()
				<-time.After(logBatchDrainTimeout - time.Second)
				synctest.Wait()
				assert.Empty(t, closed)
				assert.Equal(t, tc.waits, pool.Stats().WaitCount)
				require.NoError(t, hold.Rollback().Error)
				require.NoError(t, <-closed)
				assert.Equal(t, []int64{2}, writes)
				var ids []string
				require.NoError(t, db.Model(&Log{}).Order("id").Pluck("request_id", &ids).Error)
				assert.Equal(t, []string{"one", "two"}, ids)
			})
		})
	}
}

func TestCloseLogBatchBlockedCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		connector := &logBatchCommitConnector{}
		pool := sql.OpenDB(connector)
		db := setupLogBatchDB(t, 1, sqlite.Dialector{Conn: pool})
		entered, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		connector.nextCommit = func(tx driver.Tx) error {
			close(entered)
			<-release
			return tx.Commit()
		}
		require.NoError(t, enqueueConsumeLog(&Log{RequestId: "blocked"}))
		<-entered
		closed := make(chan error, 2)
		go func() { closed <- CloseLogBatch() }()
		<-time.After(logBatchWriteTimeout)
		synctest.Wait()
		assert.Empty(t, closed, "the transaction deadline cannot interrupt driver.Tx.Commit")
		go func() { closed <- CloseLogBatch() }()
		<-time.After(logBatchDrainTimeout - logBatchWriteTimeout)
		synctest.Wait()
		require.Len(t, closed, 2, "both callers must observe the original shutdown deadline")
		assert.ErrorIs(t, <-closed, context.DeadlineExceeded)
		assert.ErrorIs(t, <-closed, context.DeadlineExceeded)
		assert.Equal(t, 1, pool.Stats().InUse)
		assert.ErrorIs(t, enqueueConsumeLog(&Log{RequestId: "late"}), errLogBatchClosed)
		release <- struct{}{}
		synctest.Wait()
		require.NoError(t, CloseLogBatch())
		var ids []string
		require.NoError(t, db.Model(&Log{}).Pluck("request_id", &ids).Error)
		assert.Equal(t, []string{"blocked"}, ids)
	})
}

func TestCloseLogBatchLateCommitRollback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		connector := &logBatchCommitConnector{}
		db := setupLogBatchDB(t, 2, sqlite.Dialector{Conn: sql.OpenDB(connector)})
		entered := make(chan struct{})
		connector.nextCommit = func(tx driver.Tx) error {
			close(entered)
			<-time.After(logBatchWriteTimeout + time.Second)
			if err := tx.Rollback(); err != nil {
				return err
			}
			return pgx.ErrTxCommitRollback
		}
		var writes []int64
		require.NoError(t, db.Callback().Create().After("gorm:create").Register("test:count_inserts", func(tx *gorm.DB) {
			writes = append(writes, tx.RowsAffected)
		}))
		require.NoError(t, enqueueConsumeLog(&Log{RequestId: "one"}))
		require.NoError(t, enqueueConsumeLog(&Log{RequestId: "two"}))
		<-entered
		require.NoError(t, CloseLogBatch())
		assert.Equal(t, []int64{2, 1, 1}, writes)
		var ids []string
		require.NoError(t, db.Model(&Log{}).Order("id").Pluck("request_id", &ids).Error)
		assert.Equal(t, []string{"one", "two"}, ids)
	})
}

func TestCloseLogBatchCommitTimeoutDoesNotReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		connector := &logBatchCommitConnector{}
		db := setupLogBatchDB(t, 1, sqlite.Dialector{Conn: sql.OpenDB(connector)})
		committed := make(chan struct{})
		connector.nextCommit = func(tx driver.Tx) error {
			if err := tx.Commit(); err != nil {
				return err
			}
			close(committed)
			// Lose the acknowledgement after the original write deadline,
			// while shutdown still has time to retry a failed BEGIN.
			<-time.After(logBatchWriteTimeout + time.Second)
			return context.DeadlineExceeded
		}
		require.NoError(t, enqueueConsumeLog(&Log{RequestId: "committed"}))
		<-committed
		require.NoError(t, CloseLogBatch())
		var ids []string
		require.NoError(t, db.Model(&Log{}).Pluck("request_id", &ids).Error)
		assert.Equal(t, []string{"committed"}, ids)
	})
}

func TestCloseLogBatchBlockedDatabase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// With one batch already blocked, three queued batches would outlive the drain budget.
		const backlog = 2*logBatchSize + 1
		db := setupLogBatchTest(t, backlog)
		hold := db.Begin()
		require.NoError(t, hold.Error)
		defer hold.Rollback()
		require.NoError(t, enqueueConsumeLog(&Log{RequestId: "running"}))
		<-time.After(logBatchInterval)
		synctest.Wait()
		for i := range backlog {
			require.NoError(t, enqueueConsumeLog(&Log{RequestId: strconv.Itoa(i)}))
		}
		fallback := make(chan error, 1)
		go func() { fallback <- enqueueConsumeLog(&Log{RequestId: "full"}) }()
		synctest.Wait()

		closed := make(chan struct{}, 1)
		go func() {
			CloseLogBatch()
			closed <- struct{}{}
		}()
		<-time.After(logBatchDrainTimeout)
		synctest.Wait()
		require.Len(t, closed, 1, "close must finish while the only connection is still held")
		assert.ErrorIs(t, <-fallback, context.DeadlineExceeded)
		require.NoError(t, hold.Rollback().Error)
		var count int64
		require.NoError(t, db.Model(&Log{}).Count(&count).Error)
		assert.Zero(t, count)
	})
}

func TestFlushLogBatchRetryDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := setupLogBatchTest(t, 3)
		var attempts []string
		var hold *gorm.DB
		require.NoError(t, db.Callback().Create().Before("gorm:begin_transaction").Register("test:block_retry", func(tx *gorm.DB) {
			row, ok := tx.Statement.Dest.(*Log)
			if !ok {
				tx.AddError(errors.New("reject batch"))
				return
			}
			attempts = append(attempts, row.RequestId)
			if row.RequestId == "blocked" {
				hold = db.Begin() // Keep the only connection until the retry times out.
			}
		}))
		flushLogBatch([]*Log{{RequestId: "saved"}, {RequestId: "blocked"}, {RequestId: "later"}})
		require.NotNil(t, hold)
		require.NoError(t, hold.Rollback().Error)
		assert.Equal(t, []string{"saved", "blocked"}, attempts)
		var ids []string
		require.NoError(t, db.Model(&Log{}).Pluck("request_id", &ids).Error)
		assert.Equal(t, []string{"saved"}, ids)
	})
}

func TestFlushLogBatchRetriesRolledBackRows(t *testing.T) {
	db := setupLogBatchTest(t, 3)
	// SQLite can reuse a rolled-back ID before the first retry gets a turn.
	var concurrentErr error
	require.NoError(t, db.Callback().Create().Before("gorm:begin_transaction").Register("test:interleave_write", func(tx *gorm.DB) {
		if row, ok := tx.Statement.Dest.(*Log); ok && row.RequestId == "id-a" {
			concurrentErr = db.Create(&Log{RequestId: "other"}).Error
		}
	}))
	var attempts []int64
	require.NoError(t, db.Callback().Create().Before("gorm:commit_or_rollback_transaction").Register("test:reject_bad_row", func(tx *gorm.DB) {
		attempts = append(attempts, tx.RowsAffected)
		if row, ok := tx.Statement.Dest.(*Log); !ok || row.Content == "bad" {
			tx.AddError(errors.New("invalid log"))
		}
	}))
	batch := []*Log{{Content: "a", RequestId: "id-a"}, {Content: "bad"}, {Content: "c", RequestId: "id-c"}}
	flushLogBatch(batch)
	require.NoError(t, concurrentErr)
	assert.Equal(t, []int64{3, 1, 1, 1, 1}, attempts)
	var ids []string
	require.NoError(t, db.Model(&Log{}).Order("id").Pluck("request_id", &ids).Error)
	assert.Equal(t, []string{"other", "id-a", "id-c"}, ids)
}

func TestFlushLogBatchCommitOutcome(t *testing.T) {
	for _, tc := range []struct {
		name      string
		commitErr error
		rollback  bool
	}{
		{"rollback status", fmt.Errorf("commit: %w", pgx.ErrTxCommitRollback), true},
		{"deferred unique constraint", fmt.Errorf("commit: %w", &pgconn.PgError{Code: "23505"}), true},
		{"exclusion constraint", &pgconn.PgError{Code: "23P01"}, true},
		{"transaction rollback", &pgconn.PgError{Code: "40000"}, true},
		{"serialization failure", &pgconn.PgError{Code: "40001"}, true},
		{"transaction integrity violation", &pgconn.PgError{Code: "40002"}, true},
		{"deadlock", fmt.Errorf("commit: %w", &pgconn.PgError{Code: "40P01"}), true},
		{"mysql deadlock", &mysql.MySQLError{Number: 1213, SQLState: [5]byte{'4', '0', '0', '0', '1'}}, true},
		{"lost acknowledgement", errors.New("lost commit acknowledgement"), false},
		{"commit timeout", context.DeadlineExceeded, false},
		{"completion unknown", &pgconn.PgError{Code: "40003"}, false},
		{"transaction resolution unknown", &pgconn.PgError{Code: "08007"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			connector := &logBatchCommitConnector{}
			db := setupLogBatchDB(t, 2, sqlite.Dialector{Conn: sql.OpenDB(connector)})
			connector.nextCommit = func(tx driver.Tx) error {
				finish := tx.Commit
				if tc.rollback {
					finish = tx.Rollback
				}
				if err := finish(); err != nil {
					return err
				}
				return tc.commitErr
			}
			var writes []int64
			require.NoError(t, db.Callback().Create().After("gorm:create").Register("test:count_inserts", func(tx *gorm.DB) {
				writes = append(writes, tx.RowsAffected)
			}))
			flushLogBatch([]*Log{{RequestId: "one"}, {RequestId: "two"}})
			if tc.rollback {
				assert.Equal(t, []int64{2, 1, 1}, writes)
			} else {
				assert.Equal(t, []int64{2}, writes)
			}
			var ids []string
			require.NoError(t, db.Model(&Log{}).Pluck("request_id", &ids).Error)
			assert.ElementsMatch(t, []string{"one", "two"}, ids)
		})
	}
}

func TestEnqueueConsumeLogBypass(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		dbType  common.DatabaseType
	}{
		{"disabled", false, common.DatabaseTypeSQLite},
		{"clickhouse", true, common.DatabaseTypeClickHouse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupLogBatchTest(t, 1)
			common.LogBatchEnabled = tc.enabled
			common.SetLogDatabaseType(tc.dbType)
			InitLogBatcher()
			log := &Log{Type: LogTypeConsume, Content: "sync"}
			require.NoError(t, enqueueConsumeLog(log))
			var row Log
			require.NoError(t, db.First(&row).Error)
			assert.Equal(t, "sync", row.Content)
			assert.NotEmpty(t, row.RequestId)
			assert.Equal(t, log.RequestId, row.RequestId)
		})
	}
}
