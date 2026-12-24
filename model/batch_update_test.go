package model

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupQuotaBatchTest(t *testing.T) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{PrepareStmt: true})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { assert.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&User{}, &Token{}, &Channel{}))
	oldDB, oldRedis, oldInterval := DB, common.RedisEnabled, common.BatchUpdateInterval
	DB, common.RedisEnabled, common.BatchUpdateInterval = db, false, 1
	t.Cleanup(func() {
		DB, common.RedisEnabled, common.BatchUpdateInterval = oldDB, oldRedis, oldInterval
	})
	resetBatchUpdateTestState(t)
	common.BatchUpdateEnabled = true
}

func TestQuotaBatchMergesUsageAndBalances(t *testing.T) {
	setupQuotaBatchTest(t)
	user := createReserveTestUser(t, 100)
	token := createReserveTestToken(t, 30)
	refunded := createReserveTestToken(t, 20)
	channel := Channel{Name: "usage", UsedQuota: 8}
	require.NoError(t, DB.Create(&channel).Error)
	require.NoError(t, IncreaseUserQuota(user.Id, 3, true))

	writes := map[string]int{}
	require.NoError(t, DB.Callback().Update().After("gorm:update").Register("test:count_quota_updates", func(tx *gorm.DB) {
		writes[tx.Statement.Table]++
	}))
	require.NoError(t, DecreaseUserQuota(user.Id, 13, false))
	require.NoError(t, IncreaseUserQuota(user.Id, 4, false))
	UpdateUserUsedQuotaAndRequestCount(user.Id, 13)
	UpdateUserUsedQuotaAndRequestCount(user.Id, 0)
	UpdateUserUsedQuota(user.Id, -4)
	require.NoError(t, DecreaseTokenQuota(token.Id, token.Key, 13))
	require.NoError(t, IncreaseTokenQuota(token.Id, token.Key, 2))
	require.NoError(t, DecreaseTokenQuota(refunded.Id, refunded.Key, 5))
	require.NoError(t, IncreaseTokenQuota(refunded.Id, refunded.Key, 5))
	UpdateChannelUsedQuota(channel.Id, 13)
	UpdateChannelUsedQuota(channel.Id, -4)
	assert.Equal(t, 103, getUserQuotaFromDB(t, user.Id))
	assert.Empty(t, writes)
	require.NoError(t, batchUpdate())
	require.NoError(t, CloseBatchUpdater())
	assert.Equal(t, map[string]int{"users": 1, "channels": 1, "tokens": 2}, writes)
	require.NoError(t, DB.First(&user, user.Id).Error)
	assert.Equal(t, 94, user.Quota)
	assert.Equal(t, 9, user.UsedQuota)
	assert.Equal(t, 2, user.RequestCount)
	require.NoError(t, DB.First(&channel, channel.Id).Error)
	assert.EqualValues(t, 17, channel.UsedQuota)
	token = getTokenFromDB(t, token.Id)
	assert.Equal(t, 19, token.RemainQuota)
	assert.Equal(t, 11, token.UsedQuota)
	refunded = getTokenFromDB(t, refunded.Id)
	assert.Equal(t, 20, refunded.RemainQuota)
	assert.Zero(t, refunded.UsedQuota)
	assert.Positive(t, refunded.AccessedTime)
}

func TestQuotaBatchConcurrentCloseJoinsTickerAndDrains(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupQuotaBatchTest(t)
		user := createReserveTestUser(t, 100)
		running, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		writes := 0
		require.NoError(t, DB.Callback().Update().After("gorm:update").Register("test:block_first_update", func(*gorm.DB) {
			writes++
			if writes == 1 {
				close(running)
				<-release
			}
		}))
		InitBatchUpdater()
		InitBatchUpdater()
		require.NoError(t, DecreaseUserQuota(user.Id, 10, false))
		<-running
		require.NoError(t, IncreaseUserQuota(user.Id, 3, false))
		UpdateUserUsedQuotaAndRequestCount(user.Id, 7)

		start, closed := make(chan struct{}), make(chan error, 2)
		var admissions [4]error
		for i := range admissions {
			go func() {
				<-start
				admissions[i] = DecreaseUserQuota(user.Id, i+1, false)
			}()
		}
		for range 2 {
			go func() {
				<-start
				closed <- CloseBatchUpdater()
			}()
		}
		close(start)
		synctest.Wait()
		assert.Empty(t, closed)
		assert.ErrorIs(t, IncreaseUserQuota(user.Id, 1, false), errBatchClosed)
		release <- struct{}{}
		require.NoError(t, <-closed)
		require.NoError(t, <-closed)
		InitBatchUpdater()
		assert.ErrorIs(t, persistTokenQuotaDelta(1, 1), errBatchClosed)
		<-time.After(2 * time.Second) // virtual time, past another tick
		assert.Equal(t, 2, writes)
		want := 93
		for i, err := range admissions {
			if err == nil {
				want -= i + 1
			} else {
				assert.ErrorIs(t, err, errBatchClosed)
			}
		}
		require.NoError(t, DB.First(&user, user.Id).Error)
		assert.Equal(t, want, user.Quota)
		assert.Equal(t, 7, user.UsedQuota)
		assert.Equal(t, 1, user.RequestCount)
	})
}

func TestQuotaBatchFullShardWritesOnlyNewDeltaAndJoinsClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupQuotaBatchTest(t)
		user := createReserveTestUser(t, 100)
		require.NoError(t, DecreaseUserQuota(user.Id, 7, false))
		hold := DB.Begin()
		require.NoError(t, hold.Error)
		require.ErrorIs(t, batchUpdate(), context.DeadlineExceeded)
		require.NoError(t, hold.Rollback().Error)

		// Model the remaining retry slots as occupied, keeping one real retry.
		shards := quotaUpdates.shards[:]
		shards[user.Id%len(shards)].inFlight = quotaBatchShardLimit
		require.ErrorContains(t, DecreaseUserQuota(user.Id+len(shards), 2, false), "missing")
		entered, release := blockQuotaCommit(t)
		defer close(release)
		written, closed := make(chan error, 1), make(chan error, 1)
		go func() { written <- IncreaseUserQuota(user.Id, 3, false) }()
		<-entered
		assert.Equal(t, 103, getUserQuotaFromDB(t, user.Id))
		go func() { closed <- CloseBatchUpdater() }()
		synctest.Wait()
		assert.Empty(t, closed)
		assert.ErrorIs(t, DecreaseUserQuota(user.Id, 1, false), errBatchClosed)
		release <- struct{}{}
		require.NoError(t, <-written)
		require.NoError(t, <-closed)
		assert.Equal(t, 96, getUserQuotaFromDB(t, user.Id))
	})
}

func TestQuotaBatchRollbackPreservesConcurrentDeltas(t *testing.T) {
	setupQuotaBatchTest(t)
	user := createReserveTestUser(t, 100)
	token := createReserveTestToken(t, 80)
	require.NoError(t, DecreaseUserQuota(user.Id, 20, false))
	require.NoError(t, DecreaseTokenQuota(token.Id, token.Key, 20))
	UpdateUserUsedQuotaAndRequestCount(user.Id, 20)
	failure := errors.New("injected update failure")
	writes := 0
	require.NoError(t, DB.Callback().Update().After("gorm:update").Register("test:fail_second_update", func(tx *gorm.DB) {
		writes++
		if writes == 2 {
			UpdateUserUsedQuotaAndRequestCount(user.Id, 4)
			tx.AddError(failure)
		}
	}))
	require.ErrorIs(t, batchUpdate(), failure)
	assert.Equal(t, 100, getUserQuotaFromDB(t, user.Id))
	assert.Equal(t, 80, getTokenFromDB(t, token.Id).RemainQuota)
	require.NoError(t, DecreaseUserQuota(user.Id, 4, false))
	require.NoError(t, CloseBatchUpdater())
	require.NoError(t, DB.First(&user, user.Id).Error)
	assert.Equal(t, 76, user.Quota)
	assert.Equal(t, 24, user.UsedQuota)
	assert.Equal(t, 2, user.RequestCount)
	assert.Equal(t, 60, getTokenFromDB(t, token.Id).RemainQuota)
}

func TestQuotaBatchOverflowAndFinalRollbackIsolation(t *testing.T) {
	setupQuotaBatchTest(t)
	user := createReserveTestUser(t, 30)
	channel := Channel{Name: "full", UsedQuota: math.MaxInt64}
	require.NoError(t, DB.Create(&channel).Error)
	require.NoError(t, IncreaseUserQuota(user.Id, math.MaxInt, false))
	assert.ErrorIs(t, IncreaseUserQuota(user.Id, 1, false), errBatchOverflow)
	require.NoError(t, DecreaseUserQuota(user.Id, math.MaxInt-7, false))
	UpdateChannelUsedQuota(channel.Id, 1)
	require.ErrorContains(t, batchUpdate(), "overflow")
	assert.Equal(t, 30, getUserQuotaFromDB(t, user.Id))
	require.ErrorContains(t, batchUpdate(), "overflow")
	assert.Equal(t, 37, getUserQuotaFromDB(t, user.Id), "a bad channel must not block other accounts on retry")
	require.ErrorContains(t, CloseBatchUpdater(), "overflow")
	require.Error(t, CloseBatchUpdater())
	assert.Equal(t, 37, getUserQuotaFromDB(t, user.Id))
	require.NoError(t, DB.First(&channel, channel.Id).Error)
	assert.Equal(t, int64(math.MaxInt64), channel.UsedQuota)
}

func TestQuotaBatchLockedChannelsDoNotStarveBalances(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupQuotaBatchTest(t)
		first := createReserveTestUser(t, 100)
		fresh := createReserveTestUser(t, 80)
		channels := make([]Channel, 6)
		require.NoError(t, DB.Create(&channels).Error)
		locked := true
		require.NoError(t, DB.Callback().Update().After("gorm:update").Register("test:locked_channels", func(tx *gorm.DB) {
			if locked && tx.Statement.Table == "channels" {
				// Keep the in-memory connection while simulating a lock timeout.
				require.NoError(t, tx.Statement.ConnPool.(gorm.TxCommitter).Rollback())
				<-tx.Statement.Context.Done()
				synctest.Wait() // deliver a coincident flush deadline before the next row
			}
		}))
		for _, channel := range channels {
			UpdateChannelUsedQuota(channel.Id, 3)
		}
		require.NoError(t, DecreaseUserQuota(first.Id, 7, false))
		require.ErrorIs(t, batchUpdate(), context.DeadlineExceeded)
		require.NoError(t, DecreaseUserQuota(fresh.Id, 4, false))
		require.ErrorIs(t, batchUpdate(), context.DeadlineExceeded)
		assert.Equal(t, 76, getUserQuotaFromDB(t, fresh.Id))
		require.ErrorIs(t, batchUpdate(), context.DeadlineExceeded)
		assert.Equal(t, 93, getUserQuotaFromDB(t, first.Id))

		locked = false
		require.NoError(t, CloseBatchUpdater())
		var applied int64
		require.NoError(t, DB.Model(&Channel{}).Where("used_quota = ?", 3).Count(&applied).Error)
		assert.EqualValues(t, len(channels), applied)
	})
}

func TestQuotaBatchBadUsageDoesNotBlockWallet(t *testing.T) {
	setupQuotaBatchTest(t)
	user := createReserveTestUser(t, 100)
	require.NoError(t, DB.Model(&user).Update("used_quota", math.MaxInt64).Error)
	UpdateUserUsedQuotaAndRequestCount(user.Id, 3)
	require.NoError(t, DecreaseUserQuota(user.Id, 10, false))
	require.ErrorContains(t, batchUpdate(), "overflow")
	assert.Equal(t, 100, getUserQuotaFromDB(t, user.Id))

	// Another mixed delta, then a standalone refund, while usage still fails.
	UpdateUserUsedQuotaAndRequestCount(user.Id, 2)
	require.NoError(t, DecreaseUserQuota(user.Id, 7, false))
	require.ErrorContains(t, batchUpdate(), "overflow")
	assert.Equal(t, 83, getUserQuotaFromDB(t, user.Id))
	require.NoError(t, IncreaseUserQuota(user.Id, 4, false))
	require.ErrorContains(t, batchUpdate(), "overflow")
	require.NoError(t, DB.First(&user, user.Id).Error)
	assert.Equal(t, 87, user.Quota)
	assert.Equal(t, 2, user.RequestCount)
	assert.Equal(t, math.MaxInt64, user.UsedQuota)

	require.NoError(t, DB.Model(&user).Update("used_quota", 0).Error)
	require.NoError(t, CloseBatchUpdater())
	require.NoError(t, DB.First(&user, user.Id).Error)
	assert.Equal(t, 87, user.Quota)
	assert.Equal(t, 2, user.RequestCount)
	assert.Equal(t, 5, user.UsedQuota)
}

func TestQuotaBatchCloseIsolatesFailedColumnAndRow(t *testing.T) {
	setupQuotaBatchTest(t)
	user := createReserveTestUser(t, 100)
	other := createReserveTestUser(t, 10)
	require.NoError(t, DB.Exec(`CREATE TRIGGER reject_count BEFORE UPDATE OF request_count ON users
		BEGIN SELECT RAISE(ABORT, 'counter unavailable'); END`).Error)
	UpdateUserUsedQuotaAndRequestCount(user.Id, -4)
	require.NoError(t, IncreaseUserQuota(user.Id, 4, false))
	require.NoError(t, DecreaseUserQuota(other.Id, 3, false))
	require.ErrorContains(t, CloseBatchUpdater(), "counter unavailable")
	require.ErrorContains(t, CloseBatchUpdater(), "counter unavailable")
	require.NoError(t, DB.First(&user, user.Id).Error)
	assert.Equal(t, 104, user.Quota)
	assert.Equal(t, -4, user.UsedQuota)
	assert.Zero(t, user.RequestCount)
	assert.Equal(t, 7, getUserQuotaFromDB(t, other.Id))
}

type quotaFaultPool struct {
	*sql.DB
	fault  error
	finish func(context.Context, *sql.Tx) error
}

type quotaFaultTx struct {
	*sql.Tx
	finish func() error
}

func (p *quotaFaultPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil || (p.fault == nil && p.finish == nil) {
		return tx, err
	}
	fault, finish := p.fault, p.finish
	p.fault, p.finish = nil, nil
	return &quotaFaultTx{tx, func() error {
		if finish != nil {
			return finish(ctx, tx)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return fault
	}}, nil
}

func (tx *quotaFaultTx) Commit() error   { return tx.finish() }
func (tx *quotaFaultTx) Rollback() error { return tx.finish() }

func blockQuotaCommit(t *testing.T) (entered, release chan struct{}) {
	t.Helper()
	pool, err := DB.DB()
	require.NoError(t, err)
	entered, release = make(chan struct{}), make(chan struct{})
	DB.Statement.ConnPool = &quotaFaultPool{DB: pool, finish: func(_ context.Context, tx *sql.Tx) error {
		err := tx.Commit()
		close(entered)
		<-release // COMMIT acknowledgement ignores context cancellation.
		return err
	}}
	return entered, release
}

func TestQuotaBatchUncertainCommitIsNeverReplayed(t *testing.T) {
	for _, tc := range []struct {
		name             string
		fault            error
		rollback, expire bool
	}{
		{"serialization", &pgconn.PgError{Code: "40001"}, true, false},
		{"auto rollback before commit", sql.ErrTxDone, true, true},
		{"tx done without cancellation", sql.ErrTxDone, false, false},
		{"lost acknowledgement", errors.New("lost quota commit acknowledgement"), false, false},
		{"timeout after commit", context.DeadlineExceeded, false, true},
		{"completion unknown", &pgconn.PgError{Code: "40003"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				setupQuotaBatchTest(t)
				user := createReserveTestUser(t, 100)
				pool, err := DB.DB()
				require.NoError(t, err)
				DB.Statement.ConnPool = &quotaFaultPool{DB: pool, finish: func(ctx context.Context, tx *sql.Tx) error {
					if tc.rollback {
						require.NoError(t, tx.Rollback())
					} else {
						require.NoError(t, tx.Commit())
					}
					if tc.expire {
						<-ctx.Done()
						if tc.rollback {
							return tx.Commit() // auto-rollback won after the last context check
						}
					}
					return tc.fault
				}}
				require.NoError(t, DecreaseUserQuota(user.Id, 10, false))
				err = batchUpdate()
				require.ErrorIs(t, err, tc.fault)
				if tc.rollback {
					require.NotErrorIs(t, err, errBatchUncertain)
					assert.Equal(t, 100, getUserQuotaFromDB(t, user.Id))
				} else {
					require.ErrorIs(t, err, errBatchUncertain)
				}
				require.NoError(t, CloseBatchUpdater())
				assert.Equal(t, 90, getUserQuotaFromDB(t, user.Id))
			})
		})
	}
}

func TestQuotaBatchUnknownRollbackRetainsUntouchedRows(t *testing.T) {
	setupQuotaBatchTest(t)
	first := createReserveTestUser(t, 100)
	other := createReserveTestUser(t, 80)
	pool, err := DB.DB()
	require.NoError(t, err)
	fault := errors.New("rollback acknowledgement lost")
	DB.Statement.ConnPool = &quotaFaultPool{DB: pool, fault: fault}
	require.NoError(t, DB.Callback().Update().After("gorm:update").Register("test:reject_first", func(tx *gorm.DB) {
		if _, ok := tx.Statement.ConnPool.(*quotaFaultTx); ok {
			tx.AddError(errors.New("failed after update"))
		}
	}))
	require.NoError(t, DecreaseUserQuota(first.Id, 5, false))
	require.NoError(t, DecreaseUserQuota(other.Id, 8, false))
	require.ErrorIs(t, batchUpdate(), fault)
	require.NoError(t, CloseBatchUpdater())
	assert.Equal(t, 95, getUserQuotaFromDB(t, first.Id))
	assert.Equal(t, 72, getUserQuotaFromDB(t, other.Id))
}

func TestQuotaBatchWorkerUncertainCommitReachesClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupQuotaBatchTest(t)
		user := createReserveTestUser(t, 100)
		pool, err := DB.DB()
		require.NoError(t, err)
		fault := errors.New("lost worker commit")
		DB.Statement.ConnPool = &quotaFaultPool{DB: pool, fault: fault}
		require.NoError(t, DecreaseUserQuota(user.Id, 5, false))
		InitBatchUpdater()
		<-time.After(time.Second)
		synctest.Wait()
		require.NoError(t, IncreaseUserQuota(user.Id, 2, false))
		require.ErrorIs(t, CloseBatchUpdater(), fault)
		require.ErrorIs(t, CloseBatchUpdater(), fault)
		assert.Equal(t, 97, getUserQuotaFromDB(t, user.Id))
	})
}

func TestQuotaBatchWriteDeadlineRetainsPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupQuotaBatchTest(t)
		user := createReserveTestUser(t, 100)
		hold := DB.Begin()
		require.NoError(t, hold.Error)
		defer hold.Rollback()
		require.NoError(t, DecreaseUserQuota(user.Id, 3, false))
		require.ErrorIs(t, batchUpdate(), context.DeadlineExceeded)
		require.NoError(t, hold.Rollback().Error)
		require.NoError(t, CloseBatchUpdater())
		assert.Equal(t, 97, getUserQuotaFromDB(t, user.Id))
	})
}

func TestQuotaBatchDeadlineAfterUpdateRetriesAutoRollback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupQuotaBatchTest(t)
		user := createReserveTestUser(t, 100)
		first := true
		require.NoError(t, DB.Callback().Update().After("gorm:update").Register("test:auto_rollback", func(tx *gorm.DB) {
			if first {
				first = false
				// Model database/sql winning the rollback race before the
				// updater calls Rollback, without discarding the in-memory DB.
				require.NoError(t, tx.Statement.ConnPool.(gorm.TxCommitter).Rollback())
				<-tx.Statement.Context.Done()
			}
		}))
		require.NoError(t, DecreaseUserQuota(user.Id, 6, false))
		err := batchUpdate()
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NotErrorIs(t, err, errBatchUncertain)
		assert.Equal(t, 100, getUserQuotaFromDB(t, user.Id))
		require.NoError(t, CloseBatchUpdater())
		assert.Equal(t, 94, getUserQuotaFromDB(t, user.Id))
	})
}

func TestQuotaBatchCloseBoundsUnresponsiveCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupQuotaBatchTest(t)
		user := createReserveTestUser(t, 100)
		entered, release := blockQuotaCommit(t)
		defer close(release)
		require.NoError(t, DecreaseUserQuota(user.Id, 6, false))
		closed := make(chan error, 2)
		go func() { closed <- CloseBatchUpdater() }()
		<-entered
		<-time.After(time.Second)
		go func() { closed <- CloseBatchUpdater() }()
		<-time.After(quotaBatchDrainTimeout - time.Second)
		synctest.Wait()
		require.Len(t, closed, 2)
		assert.ErrorIs(t, <-closed, context.DeadlineExceeded)
		assert.ErrorIs(t, <-closed, context.DeadlineExceeded)
		release <- struct{}{}
		synctest.Wait()
		assert.Equal(t, 94, getUserQuotaFromDB(t, user.Id))
	})
}

func TestQuotaBatchCloseSharesDeadlineWithWorkerAndBacklog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupQuotaBatchTest(t)
		hold := DB.Begin()
		require.NoError(t, hold.Error)
		defer hold.Rollback()
		InitBatchUpdater()
		require.NoError(t, DecreaseUserQuota(1, 1, false))
		<-time.After(time.Second)
		synctest.Wait()
		for i := range 2*quotaBatchSize + 1 {
			require.NoError(t, DecreaseUserQuota(i+2, 1, false))
		}
		closed := make(chan error, 1)
		go func() { closed <- CloseBatchUpdater() }()
		<-time.After(quotaBatchDrainTimeout)
		synctest.Wait()
		require.Len(t, closed, 1, "drain must finish while the connection is still held")
		require.ErrorIs(t, <-closed, context.DeadlineExceeded)
		require.ErrorIs(t, CloseBatchUpdater(), context.DeadlineExceeded)
	})
}

type quotaMetadataPool struct{ *sql.DB }

func (p quotaMetadataPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("storage check missing deadline")
	}
	return p.DB.QueryContext(ctx, strings.ReplaceAll(query, "DATABASE()", "'main'"), args...)
}

func TestQuotaBatchRequiresTransactionalMySQLTables(t *testing.T) {
	setupQuotaBatchTest(t)
	previous := common.MainDatabaseType()
	defer common.SetMainDatabaseType(previous)
	common.SetMainDatabaseType(common.DatabaseTypeMySQL)
	require.NoError(t, DB.Exec(`ATTACH DATABASE ':memory:' AS information_schema`).Error)
	require.NoError(t, DB.Exec(`CREATE TABLE information_schema.TABLES (TABLE_SCHEMA TEXT, TABLE_NAME TEXT, ENGINE TEXT)`).Error)
	require.NoError(t, DB.Exec(`INSERT INTO information_schema.TABLES VALUES
		('main','users','InnoDB'), ('main','channels','InnoDB'), ('main','tokens','MyISAM'), ('other','tokens','InnoDB')`).Error)
	pool, err := DB.DB()
	require.NoError(t, err)
	DB.Statement.ConnPool = quotaMetadataPool{pool}
	require.ErrorContains(t, checkQuotaBatchStorage(DB), "InnoDB")
	common.BatchUpdateEnabled = false
	require.NoError(t, checkQuotaBatchStorage(DB))
	common.BatchUpdateEnabled = true
	require.NoError(t, DB.Exec(`UPDATE information_schema.TABLES SET ENGINE='InnoDB' WHERE TABLE_NAME='tokens'`).Error)
	require.NoError(t, checkQuotaBatchStorage(DB))
}
