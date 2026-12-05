// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package model

import (
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// useCommandSharedPoolDB prepares a database with both the channel tables and
// the shared commandcode.ai account pool, so the pool-aware helpers can be
// exercised for Command (62) and Command Go (63).
func useCommandSharedPoolDB(t *testing.T) {
	t.Helper()
	previousDB := DB
	previousType := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.AutoMigrate(&Channel{}, &Ability{}, &CommandGoAccount{}, &CommandChannelUsage{}, &CommandPoolUsage{}))
	DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		DB = previousDB
		common.SetMainDatabaseType(previousType)
	})
}

func createSharedPoolTestChannel(t *testing.T, channelType int, models string) *Channel {
	t.Helper()
	channel := &Channel{
		Type:   channelType,
		Status: common.ChannelStatusEnabled,
		Key:    "channel-key",
		Models: models,
	}
	require.NoError(t, DB.Create(channel).Error)
	return channel
}

func createSharedPoolTestAccount(t *testing.T, channelID int, apiKey string) {
	t.Helper()
	require.NoError(t, DB.Create(&CommandGoAccount{
		ChannelId: channelID,
		Name:      apiKey,
		ApiKey:    apiKey,
		Status:    CommandGoAccountStatusActive,
	}).Error)
}

func TestChannelUsesCommandAccountPoolOnlyWhenAccountsExist(t *testing.T) {
	useCommandSharedPoolDB(t)

	commandWithoutPool := createSharedPoolTestChannel(t, constant.ChannelTypeCommand, CommandFlashModel)
	assert.False(t, ChannelUsesCommandAccountPool(commandWithoutPool), "a 62 channel without accounts keeps single-key mode")

	commandWithPool := createSharedPoolTestChannel(t, constant.ChannelTypeCommand, CommandFlashModel)
	createSharedPoolTestAccount(t, commandWithPool.Id, "user_pooled01")
	assert.True(t, ChannelUsesCommandAccountPool(commandWithPool), "importing an account switches 62 into pool mode")

	commandGo := createSharedPoolTestChannel(t, constant.ChannelTypeCommandGo, CommandV41FlashModel)
	assert.True(t, ChannelUsesCommandAccountPool(commandGo), "63 is always pool-served")

	other := createSharedPoolTestChannel(t, constant.ChannelTypeOpenAI, "gpt-4o")
	createSharedPoolTestAccount(t, other.Id, "user_pooled02")
	assert.False(t, ChannelUsesCommandAccountPool(other), "non-command channels never use the pool")

	assert.False(t, ChannelUsesCommandAccountPool(nil))
}

// A pooled Command (62) channel must be excluded from channel-level quota
// exactly like Command Go (63), while a non-pooled 62 keeps its quota windows.
func TestCommandCapacityFollowsPoolMode(t *testing.T) {
	useCommandSharedPoolDB(t)

	now := int64(1_800_000_000)
	exhausted := func(channelID int) {
		require.NoError(t, DB.Create(&CommandChannelUsage{
			ChannelID:      channelID,
			FiveHourUsed:   CommandFiveHourLimitMicroUSD,
			FiveHourStart:  now,
			WeekUsed:       CommandWeekLimitMicroUSD,
			WeekStart:      now,
			MonthUsed:      CommandMonthLimitMicroUSD,
			MonthStart:     now,
			RPMWindowStart: now,
		}).Error)
	}

	pooled := createSharedPoolTestChannel(t, constant.ChannelTypeCommand, CommandFlashModel)
	createSharedPoolTestAccount(t, pooled.Id, "user_poolcap01")
	exhausted(pooled.Id)

	// Pooled 62: rolling windows are exhausted but only concurrency counts.
	available, err := CodeProviderChannelHasCapacity(pooled, CommandFlashModel, now, false)
	require.NoError(t, err)
	assert.True(t, available, "pooled 62 must ignore channel-level quota")
	available, err = CodeProviderChannelHasCapacity(pooled, CommandFlashModel, now, true)
	require.NoError(t, err)
	assert.True(t, available)

	single := createSharedPoolTestChannel(t, constant.ChannelTypeCommand, CommandFlashModel)
	exhausted(single.Id)

	// Non-pooled 62 keeps the historical channel-level quota behaviour.
	available, err = CodeProviderChannelHasCapacity(single, CommandFlashModel, now, false)
	require.NoError(t, err)
	assert.False(t, available, "non-pooled 62 still honours channel-level quota")

	// Concurrency exhaustion applies to pooled 62 as well.
	require.NoError(t, DB.Model(&CommandChannelUsage{}).
		Where("channel_id = ?", pooled.Id).
		Update("concurrency_count", operation_setting.GetOpencodeConcurrencyLimit()).Error)
	available, err = CodeProviderChannelHasCapacity(pooled, CommandFlashModel, now, true)
	require.NoError(t, err)
	assert.False(t, available)
}

// A pooled Command (62) channel must never be auto-disabled by the channel-level
// rolling-quota reconciliation; its quota lives in the pool accounts.
func TestReconcileCodeProviderQuotaSkipsPooledCommand(t *testing.T) {
	useCommandSharedPoolDB(t)

	now := int64(1_800_000_000)
	pooled := createSharedPoolTestChannel(t, constant.ChannelTypeCommand, CommandFlashModel)
	createSharedPoolTestAccount(t, pooled.Id, "user_poolreconcile01")
	require.NoError(t, DB.Create(&CommandChannelUsage{
		ChannelID:      pooled.Id,
		FiveHourUsed:   CommandFiveHourLimitMicroUSD,
		FiveHourStart:  now,
		WeekUsed:       CommandWeekLimitMicroUSD,
		WeekStart:      now,
		MonthUsed:      CommandMonthLimitMicroUSD,
		MonthStart:     now,
		RPMWindowStart: now,
	}).Error)

	require.NoError(t, ReconcileCodeProviderQuotaChannel(pooled.Id, now))

	var stored Channel
	require.NoError(t, DB.First(&stored, pooled.Id).Error)
	assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
}

// Command (62) now serves the whole provider/v1 catalogue, so a configured
// non-Command model must be an eligible candidate.
func TestCommandCandidatesAcceptAnyConfiguredModel(t *testing.T) {
	useCommandSharedPoolDB(t)

	now := int64(1_800_000_000)
	channel := createSharedPoolTestChannel(t, constant.ChannelTypeCommand, "claude-sonnet-5,gpt-6-astra")
	require.NoError(t, DB.Create(&Ability{
		Group:     "default",
		Model:     "claude-sonnet-5",
		ChannelId: channel.Id,
		Enabled:   true,
	}).Error)

	channelUsage, err := getOrCreateCommandChannelUsage(channel.Id, now)
	require.NoError(t, err)
	resetCommandChannelWindows(channelUsage, now)
	require.NoError(t, DB.Save(channelUsage).Error)

	candidates, err := GetCodeProviderCandidates("default", "claude-sonnet-5", map[int]struct{}{})
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	assert.Equal(t, channel.Id, candidates[0].Id)
}

// Channel-level quota calibration queries the upstream with the channel key.
// A pooled Command (62) channel has no usable channel key any more, so it must
// be excluded exactly like Command Go (63).
func TestListCommandCalibrationCandidatesExcludesPooledCommand(t *testing.T) {
	useCommandSharedPoolDB(t)

	pooled := createSharedPoolTestChannel(t, constant.ChannelTypeCommand, CommandFlashModel)
	createSharedPoolTestAccount(t, pooled.Id, "user_poolcalib01")
	single := createSharedPoolTestChannel(t, constant.ChannelTypeCommand, CommandFlashModel)

	candidates, err := ListCommandCalibrationCandidates()
	require.NoError(t, err)
	ids := make([]int, 0, len(candidates))
	for _, candidate := range candidates {
		ids = append(ids, candidate.Id)
	}
	assert.Contains(t, ids, single.Id)
	assert.NotContains(t, ids, pooled.Id)
}

// A pooled Command (62) channel must not accumulate channel-level quota: its
// upstream quota belongs to the pool accounts. A non-pooled 62 keeps settling so
// single-key channels keep their historical accounting.
func TestSettleCommandCostSkipsPooledCommandChannel(t *testing.T) {
	useCommandSharedPoolDB(t)

	now := time.Unix(1_800_000_000, 0)
	pooled := createSharedPoolTestChannel(t, constant.ChannelTypeCommand, CommandFlashModel)
	createSharedPoolTestAccount(t, pooled.Id, "user_poolsettle01")
	require.NoError(t, SettleCommandCostForModel(pooled.Id, CommandFlashModel, 5_000_000, now))

	var pooledChannelUsage int64
	require.NoError(t, DB.Model(&CommandChannelUsage{}).Where("channel_id = ?", pooled.Id).Count(&pooledChannelUsage).Error)
	assert.Zero(t, pooledChannelUsage, "pooled 62 must not write channel-level usage windows")
	var pooledPoolUsage int64
	require.NoError(t, DB.Model(&CommandPoolUsage{}).Count(&pooledPoolUsage).Error)
	assert.Zero(t, pooledPoolUsage)

	single := createSharedPoolTestChannel(t, constant.ChannelTypeCommand, CommandFlashModel)
	require.NoError(t, SettleCommandCostForModel(single.Id, CommandFlashModel, 5_000_000, now))

	var singleChannelUsage int64
	require.NoError(t, DB.Model(&CommandChannelUsage{}).Where("channel_id = ?", single.Id).Count(&singleChannelUsage).Error)
	assert.EqualValues(t, 1, singleChannelUsage, "a non-pooled 62 still settles channel-level usage")
}
