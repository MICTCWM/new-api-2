package model

import (
	"errors"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func useChannelRPMDB(t *testing.T) {
	t.Helper()
	previousDB := DB
	previousType := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&Channel{}, &ChannelRPMUsage{}))
	DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		DB = previousDB
		common.SetMainDatabaseType(previousType)
	})
}

func newChannelWithRPMLimit(t *testing.T, id int, channelType int, limit int) *Channel {
	t.Helper()
	channel := &Channel{
		Id:     id,
		Type:   channelType,
		Status: common.ChannelStatusEnabled,
	}
	channel.SetOtherSettings(dto.ChannelOtherSettings{ChannelRPMLimit: limit})
	return channel
}

func TestReserveChannelRPMRejectsAfterConfiguredLimit(t *testing.T) {
	useChannelRPMDB(t)
	channel := newChannelWithRPMLimit(t, 101, constant.ChannelTypeOpenAI, 2)
	now := int64(1_000)

	for i := 0; i < 2; i++ {
		allowed, resetAt, err := ReserveChannelRPM(channel, now)
		require.NoError(t, err)
		require.True(t, allowed)
		require.Equal(t, now+ChannelRPMWindowSeconds, resetAt)
	}

	allowed, _, err := ReserveChannelRPM(channel, now)
	require.NoError(t, err)
	require.False(t, allowed)

	capacity, err := ChannelHasRPMCapacity(channel, now)
	require.NoError(t, err)
	require.False(t, capacity)
}

func TestReleaseChannelRPMReservationAllowsRetry(t *testing.T) {
	useChannelRPMDB(t)
	channel := newChannelWithRPMLimit(t, 102, constant.ChannelTypeOpenAI, 1)
	now := int64(2_000)

	allowed, _, err := ReserveChannelRPM(channel, now)
	require.NoError(t, err)
	require.True(t, allowed)

	allowed, _, err = ReserveChannelRPM(channel, now)
	require.NoError(t, err)
	require.False(t, allowed)

	require.NoError(t, ReleaseChannelRPM(channel, now+1))
	allowed, _, err = ReserveChannelRPM(channel, now+1)
	require.NoError(t, err)
	require.True(t, allowed)
}

func TestChannelRPMWindowResetsAfterOneMinute(t *testing.T) {
	useChannelRPMDB(t)
	channel := newChannelWithRPMLimit(t, 103, constant.ChannelTypeOpenAI, 1)
	now := int64(3_000)

	allowed, _, err := ReserveChannelRPM(channel, now)
	require.NoError(t, err)
	require.True(t, allowed)

	allowed, resetAt, err := ReserveChannelRPM(channel, now+ChannelRPMWindowSeconds)
	require.NoError(t, err)
	require.True(t, allowed)
	require.Equal(t, now+ChannelRPMWindowSeconds*2, resetAt)
}

func TestChannelRPMLimitIsIndependentPerChannel(t *testing.T) {
	useChannelRPMDB(t)
	first := newChannelWithRPMLimit(t, 104, constant.ChannelTypeOpenAI, 1)
	second := newChannelWithRPMLimit(t, 105, constant.ChannelTypeOpenAI, 1)
	now := int64(4_000)

	allowed, _, err := ReserveChannelRPM(first, now)
	require.NoError(t, err)
	require.True(t, allowed)
	allowed, _, err = ReserveChannelRPM(second, now)
	require.NoError(t, err)
	require.True(t, allowed)

	firstCapacity, err := ChannelHasRPMCapacity(first, now)
	require.NoError(t, err)
	secondCapacity, err := ChannelHasRPMCapacity(second, now)
	require.NoError(t, err)
	require.False(t, firstCapacity)
	require.False(t, secondCapacity)
}

func TestChannelRPMLimitDoesNotApplyToCodeProviderChannels(t *testing.T) {
	useChannelRPMDB(t)
	now := int64(5_000)

	for _, channelType := range []int{constant.ChannelTypeOpencode, constant.ChannelTypeCommand} {
		channel := newChannelWithRPMLimit(t, channelType+100, channelType, 1)
		for i := 0; i < 2; i++ {
			allowed, resetAt, err := ReserveChannelRPM(channel, now)
			require.NoError(t, err)
			require.True(t, allowed)
			require.Zero(t, resetAt)
		}
		capacity, err := ChannelHasRPMCapacity(channel, now)
		require.NoError(t, err)
		require.True(t, capacity)
	}
}

func TestValidateChannelRPMLimit(t *testing.T) {
	require.NoError(t, ValidateChannelRPMLimit(0))
	require.NoError(t, ValidateChannelRPMLimit(MaxChannelRPMLimit))
	require.Error(t, ValidateChannelRPMLimit(-1))
	require.Error(t, ValidateChannelRPMLimit(MaxChannelRPMLimit+1))
}

func TestChannelConcurrencyIsReleasedExplicitlyInsteadOfByTime(t *testing.T) {
	useChannelRPMDB(t)
	channel := newChannelWithRPMLimit(t, 106, constant.ChannelTypeOpenAI, 2)
	now := int64(5_000)

	allowed, err := ReserveChannelConcurrency(channel, now)
	require.NoError(t, err)
	require.True(t, allowed)
	allowed, err = ReserveChannelConcurrency(channel, now)
	require.NoError(t, err)
	require.True(t, allowed)

	capacity, err := ChannelHasConcurrencyCapacity(channel, now+ChannelRPMWindowSeconds*2)
	require.NoError(t, err)
	require.False(t, capacity)

	require.NoError(t, ReleaseChannelConcurrency(channel))
	allowed, err = ReserveChannelConcurrency(channel, now+ChannelRPMWindowSeconds*2)
	require.NoError(t, err)
	require.True(t, allowed)

	require.NoError(t, ReleaseChannelConcurrency(channel))
	require.NoError(t, ReleaseChannelConcurrency(channel))
	capacity, err = ChannelHasConcurrencyCapacity(channel, now+ChannelRPMWindowSeconds*2)
	require.NoError(t, err)
	require.True(t, capacity)
}

func newChannelWithCapacitySettings(t *testing.T, id int, channelType int, concurrencyLimit, tpmLimit, tpmBuffer int, limitMode string) *Channel {
	t.Helper()
	channel := &Channel{
		Id:     id,
		Type:   channelType,
		Status: common.ChannelStatusEnabled,
	}
	channel.SetOtherSettings(dto.ChannelOtherSettings{
		ChannelConcurrencyLimit: concurrencyLimit,
		ChannelTPMLimit:         tpmLimit,
		ChannelTPMBuffer:        common.GetPointer(tpmBuffer),
		ChannelLimitMode:        limitMode,
	})
	require.NoError(t, DB.Create(channel).Error)
	return channel
}

func getChannelTokensUsed(t *testing.T, channelID int) int64 {
	t.Helper()
	var usage ChannelRPMUsage
	require.NoError(t, DB.Where("channel_id = ?", channelID).Find(&usage).Error)
	return usage.TokensUsed
}

func TestReserveChannelCapacityConcurrentFirstUse(t *testing.T) {
	useChannelRPMDB(t)
	channel := newChannelWithCapacitySettings(t, 208, constant.ChannelTypeOpenAI, 2, 100, 0, ChannelLimitModeReject)
	now := common.GetTimestamp()
	available, err := ChannelHasConcurrencyCapacity(channel, now-1)
	require.NoError(t, err)
	assert.True(t, available)
	snapshot, err := GetChannelConcurrencyUsageSnapshot(channel.Id, now-1)
	require.NoError(t, err)
	assert.Zero(t, snapshot.ConcurrencyCount)
	assert.Equal(t, now-1+ChannelRPMWindowSeconds, snapshot.TPMResetAt)
	var rows []ChannelRPMUsage
	require.NoError(t, DB.Find(&rows).Error)
	require.Empty(t, rows)

	type result struct {
		allowed bool
		reason  string
		err     error
	}
	results := make([]result, 3)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			<-start
			results[i].allowed, results[i].reason, results[i].err = ReserveChannelCapacity(channel, now, 40)
		})
	}
	close(start)
	wg.Wait()
	assert.ElementsMatch(t, []result{{allowed: true}, {allowed: true}, {reason: "concurrency"}}, results)
	require.NoError(t, DB.Find(&rows).Error)
	require.Len(t, rows, 1)
	assert.Equal(t, channel.Id, rows[0].ChannelID)
	assert.Equal(t, now, rows[0].WindowStart)
	assert.Equal(t, 2, rows[0].ConcurrencyCount)
	assert.Equal(t, int64(80), rows[0].TokensUsed)
}

func TestReserveChannelCapacityPreservesCompetingReservation(t *testing.T) {
	useChannelRPMDB(t)
	channel := newChannelWithCapacitySettings(t, 209, constant.ChannelTypeOpenAI, 2, 100, 0, ChannelLimitModeReject)
	now := common.GetTimestamp()
	winner := ChannelRPMUsage{ChannelID: channel.Id, WindowStart: now - 1, RequestCount: 1, ConcurrencyCount: 1, TokensUsed: 60}
	require.NoError(t, DB.Create(&winner).Error)

	// Simulate another writer winning between the empty read and the insert.
	miss := true
	require.NoError(t, DB.Callback().Query().Before("gorm:query").Register("test:miss_usage_once", func(tx *gorm.DB) {
		if miss {
			miss = false
			tx.Where("1 = 0")
		}
	}))
	inserts := 0
	require.NoError(t, DB.Callback().Create().Before("gorm:create").Register("test:count_usage_inserts", func(*gorm.DB) {
		inserts++
	}))
	allowed, reason, err := ReserveChannelCapacity(channel, now, 41)
	require.NoError(t, err)
	assert.False(t, allowed)
	assert.Equal(t, "tpm", reason)
	assert.Equal(t, 1, inserts)

	allowed, _, err = ReserveChannelCapacity(channel, now, 40)
	require.NoError(t, err)
	require.True(t, allowed)
	require.NoError(t, RollbackChannelTPMTokens(channel, 40))
	require.NoError(t, ReleaseChannelConcurrency(channel))

	// MySQL can report zero changed rows for an exact settlement.
	require.NoError(t, DB.Callback().Update().After("gorm:update").Register("test:unchanged_usage", func(tx *gorm.DB) {
		tx.RowsAffected = 0
	}))
	require.NoError(t, SettleChannelTPMUsage(channel.Id, 60, 60))
	var got ChannelRPMUsage
	require.NoError(t, DB.Take(&got, "channel_id = ?", channel.Id).Error)
	assert.Equal(t, winner, got)
	assert.Equal(t, 1, inserts, "existing rows must not consume auto-increment IDs")
}

func TestReserveChannelCapacityRollsBackFirstInsertOnFailure(t *testing.T) {
	useChannelRPMDB(t)
	channel := newChannelWithRPMLimit(t, 210, constant.ChannelTypeOpenAI, 1)
	failure := errors.New("reservation write failed")
	require.NoError(t, DB.Callback().Update().After("gorm:update").Register("test:fail_reservation", func(tx *gorm.DB) {
		tx.AddError(failure)
	}))
	allowed, _, err := ReserveChannelCapacity(channel, 1000, 0)
	assert.ErrorIs(t, err, failure)
	assert.False(t, allowed)
	var rows []ChannelRPMUsage
	require.NoError(t, DB.Find(&rows).Error)
	assert.Empty(t, rows)
}

func TestChannelRPMUsageLockingSQL(t *testing.T) {
	useChannelRPMDB(t)
	// SQLite supplies only the transaction; both dialects generate SQL offline.
	conn, err := DB.DB()
	require.NoError(t, err)
	for _, tc := range []struct {
		kind     common.DatabaseType
		dialect  gorm.Dialector
		conflict string
	}{
		{common.DatabaseTypeMySQL, mysql.New(mysql.Config{Conn: conn, SkipInitializeWithVersion: true}), "ON DUPLICATE KEY UPDATE `id`=`id`"},
		{common.DatabaseTypePostgreSQL, postgres.New(postgres.Config{Conn: conn}), `ON CONFLICT ("channel_id") DO NOTHING`},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			common.SetMainDatabaseType(tc.kind)
			db, err := gorm.Open(tc.dialect, &gorm.Config{DryRun: true})
			require.NoError(t, err)
			var statements []string
			exists := false
			require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:usage_select", func(tx *gorm.DB) {
				statements = append(statements, tx.Statement.SQL.String())
				if exists {
					tx.RowsAffected = 1
				}
			}))
			require.NoError(t, db.Callback().Create().After("gorm:create").Register("test:usage_insert", func(tx *gorm.DB) {
				statements = append(statements, tx.Statement.SQL.String())
				exists = true
			}))
			load := func(tx *gorm.DB) error {
				_, err := getOrCreateChannelRPMUsageTx(tx, 1, 1000)
				return err
			}
			require.NoError(t, db.Transaction(load))
			require.Len(t, statements, 3)
			if tc.kind == common.DatabaseTypeMySQL {
				assert.NotContains(t, statements[0], "FOR UPDATE", "missing-key probe must not gap-lock")
			}
			assert.Contains(t, statements[1], tc.conflict)
			assert.Contains(t, statements[2], "FOR UPDATE")

			statements = nil
			require.NoError(t, db.Transaction(load))
			require.NotEmpty(t, statements)
			for _, sql := range statements {
				assert.NotContains(t, sql, "INSERT")
			}
			assert.Contains(t, statements[len(statements)-1], "FOR UPDATE")
		})
	}
}

func TestReserveChannelCapacityRejectsWhenTPMExhausted(t *testing.T) {
	useChannelRPMDB(t)
	// 1000 tokens with a 200-token buffer enforces an 800-token window cap.
	channel := newChannelWithCapacitySettings(t, 201, constant.ChannelTypeOpenAI, 0, 1000, 200, ChannelLimitModeReject)
	now := int64(6_000)

	allowed, reason, err := ReserveChannelCapacity(channel, now, 700)
	require.NoError(t, err)
	require.True(t, allowed)
	require.Empty(t, reason)

	allowed, reason, err = ReserveChannelCapacity(channel, now, 200)
	require.NoError(t, err)
	require.False(t, allowed)
	require.Equal(t, "tpm", reason)

	// The rejected attempt must not consume window tokens: the remaining 100
	// tokens stay available for a smaller request.
	allowed, _, err = ReserveChannelCapacity(channel, now, 100)
	require.NoError(t, err)
	require.True(t, allowed)
}

func TestReserveChannelCapacityRejectsWhenConcurrencyFull(t *testing.T) {
	useChannelRPMDB(t)
	channel := newChannelWithCapacitySettings(t, 202, constant.ChannelTypeOpenAI, 1, 0, 0, ChannelLimitModeQueue)
	now := int64(7_000)

	allowed, reason, err := ReserveChannelCapacity(channel, now, 0)
	require.NoError(t, err)
	require.True(t, allowed)

	allowed, reason, err = ReserveChannelCapacity(channel, now, 0)
	require.NoError(t, err)
	require.False(t, allowed)
	require.Equal(t, "concurrency", reason)

	require.NoError(t, ReleaseChannelConcurrency(channel))
	allowed, _, err = ReserveChannelCapacity(channel, now, 0)
	require.NoError(t, err)
	require.True(t, allowed)
}

func TestRollbackChannelTPMTokensReturnsReservation(t *testing.T) {
	useChannelRPMDB(t)
	channel := newChannelWithCapacitySettings(t, 203, constant.ChannelTypeOpenAI, 0, 1000, 0, ChannelLimitModeReject)
	// Rollback/settle use the real clock internally, so the reserve must too.
	now := common.GetTimestamp()

	allowed, _, err := ReserveChannelCapacity(channel, now, 900)
	require.NoError(t, err)
	require.True(t, allowed)

	// The attempt never reached the upstream: the reservation goes back and a
	// full-size request fits again.
	require.NoError(t, RollbackChannelTPMTokens(channel, 900))
	require.Equal(t, int64(0), getChannelTokensUsed(t, channel.Id))

	allowed, _, err = ReserveChannelCapacity(channel, now, 900)
	require.NoError(t, err)
	require.True(t, allowed)
}

func TestSettleChannelTPMUsageReplacesEstimateWithRealUsage(t *testing.T) {
	useChannelRPMDB(t)
	channel := newChannelWithCapacitySettings(t, 204, constant.ChannelTypeOpenAI, 0, 1000, 0, ChannelLimitModeReject)
	now := common.GetTimestamp()

	allowed, _, err := ReserveChannelCapacity(channel, now, 700)
	require.NoError(t, err)
	require.True(t, allowed)

	require.NoError(t, SettleChannelTPMUsage(channel.Id, 700, 900))
	require.Equal(t, int64(900), getChannelTokensUsed(t, channel.Id))

	// A second request both reserves and settles: estimate 100 in, real
	// prompt+completion 260 out bumps the window to the charged totals.
	allowed, _, err = ReserveChannelCapacity(channel, now, 100)
	require.NoError(t, err)
	require.True(t, allowed)
	require.NoError(t, SettleChannelTPMUsage(channel.Id, 100, 260))
	// A second request both reserves and settles: the window keeps its
	// settled 900, drops the 100-token estimate and charges the real 260.
	require.Equal(t, int64(1160), getChannelTokensUsed(t, channel.Id))
}

func TestSettleChannelTPMUsageSkipsChannelsWithoutTPMLimit(t *testing.T) {
	useChannelRPMDB(t)
	codeChannel := newChannelWithCapacitySettings(t, 205, constant.ChannelTypeOpencode, 0, 1000, 0, ChannelLimitModeReject)
	plainChannel := newChannelWithCapacitySettings(t, 206, constant.ChannelTypeOpenAI, 0, 0, 0, ChannelLimitModeReject)

	require.NoError(t, SettleChannelTPMUsage(codeChannel.Id, 100, 900))
	require.NoError(t, SettleChannelTPMUsage(plainChannel.Id, 100, 900))
	require.Equal(t, int64(0), getChannelTokensUsed(t, codeChannel.Id))
	require.Equal(t, int64(0), getChannelTokensUsed(t, plainChannel.Id))
}

func TestGetFallbackChannelRetryTimesRequiresOptIn(t *testing.T) {
	channel := &Channel{Id: 207}
	channel.SetOtherSettings(dto.ChannelOtherSettings{
		ChannelRetryTimes:    3,
		FallbackRetryEnabled: true,
	})
	require.Equal(t, 3, GetFallbackChannelRetryTimes(channel))

	channel.SetOtherSettings(dto.ChannelOtherSettings{ChannelRetryTimes: 3})
	require.Equal(t, 3, GetChannelRetryTimes(channel))
	require.Equal(t, 0, GetFallbackChannelRetryTimes(channel))

	channel.SetOtherSettings(dto.ChannelOtherSettings{
		ChannelRetryTimes:    9,
		FallbackRetryEnabled: true,
	})
	require.Equal(t, MaxChannelRetryTimes, GetFallbackChannelRetryTimes(channel))
}
