package model

import (
	"fmt"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupCommandGoAccountTestDB(t *testing.T) {
	t.Helper()
	previousDB := DB
	previousType := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.AutoMigrate(&CommandGoAccount{}))
	DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		DB = previousDB
		common.SetMainDatabaseType(previousType)
	})
}

func TestSelectCommandGoAccountRotatesEvenInSameSecond(t *testing.T) {
	setupCommandGoAccountTestDB(t)

	previousNow := commandGoNow
	fixed := time.Unix(1_700_000_000, 0)
	commandGoNow = func() time.Time { return fixed }
	t.Cleanup(func() { commandGoNow = previousNow })

	for i := 1; i <= 3; i++ {
		account := &CommandGoAccount{
			ChannelId:      1,
			Name:           fmt.Sprintf("acct-%d", i),
			ApiKey:         fmt.Sprintf("user_rota%04d", i),
			Status:         CommandGoAccountStatusActive,
			QuotaAvailable: true,
		}
		require.NoError(t, DB.Create(account).Error)
	}

	counts := map[string]int{}
	var stamps []int64
	for i := 0; i < 6; i++ {
		selected, err := SelectCommandGoAccount(1)
		require.NoError(t, err)
		require.NotNil(t, selected)
		counts[selected.Name]++
		stamps = append(stamps, selected.LastUsedAt)
	}
	for name, count := range counts {
		assert.Equal(t, 2, count, name)
	}
	for i := 1; i < len(stamps); i++ {
		assert.GreaterOrEqual(t, stamps[i], stamps[i-1], "cursor must never move backwards")
	}

	// 第 N+1 次选择开启新一轮，分布仍保持均匀。
	selected, err := SelectCommandGoAccount(1)
	require.NoError(t, err)
	require.NotNil(t, selected)
	counts[selected.Name]++
	assert.Equal(t, 3, counts["acct-1"])
	assert.Equal(t, 2, counts["acct-2"])
	assert.Equal(t, 2, counts["acct-3"])
}

// 同渠道存在可用偏好账号时，即使最久未用轮换会选到别的账号，也必须返回偏好账号。
func TestSelectCommandGoAccountPreferredPinnedToUsableAccount(t *testing.T) {
	setupCommandGoAccountTestDB(t)

	previousNow := commandGoNow
	fixed := time.Unix(1_700_000_000, 0)
	commandGoNow = func() time.Time { return fixed }
	t.Cleanup(func() { commandGoNow = previousNow })

	// rotationWinner 的 last_used_at 最旧，若偏好被忽略，轮换会选中它；
	// preferred 游标更新，仅靠偏好命中。
	rotationWinner := &CommandGoAccount{
		ChannelId:      1,
		Name:           "acct-rotation",
		ApiKey:         "user_rota_pref_r",
		Status:         CommandGoAccountStatusActive,
		QuotaAvailable: true,
		LastUsedAt:     100,
	}
	preferred := &CommandGoAccount{
		ChannelId:      1,
		Name:           "acct-preferred",
		ApiKey:         "user_rota_pref_p",
		Status:         CommandGoAccountStatusActive,
		QuotaAvailable: true,
		LastUsedAt:     900,
	}
	require.NoError(t, DB.Create(rotationWinner).Error)
	require.NoError(t, DB.Create(preferred).Error)

	selected, err := SelectCommandGoAccountPreferred(1, preferred.Id)
	require.NoError(t, err)
	require.NotNil(t, selected)
	assert.Equal(t, preferred.Id, selected.Id, "可用偏好账号必须优先于最久未用轮换")

	var refreshedRotation CommandGoAccount
	require.NoError(t, DB.First(&refreshedRotation, rotationWinner.Id).Error)
	assert.Equal(t, int64(100), refreshedRotation.LastUsedAt, "偏好命中时不得推进轮换候选的游标")
}

// 偏好账号为 no_quota / error，或属于另一个 channel_id 时，必须回退到最久未用轮换，
// 且不得返回或占用偏好账号。
func TestSelectCommandGoAccountPreferredFallsBackToRotationWhenUnavailable(t *testing.T) {
	cases := []struct {
		name      string
		preferred *CommandGoAccount
	}{
		{
			name: "no_quota",
			preferred: &CommandGoAccount{
				ChannelId:      1,
				Name:           "pref-noquota",
				ApiKey:         "user_pref_noquota",
				Status:         CommandGoAccountStatusNoQuota,
				QuotaAvailable: false,
			},
		},
		{
			name: "error",
			preferred: &CommandGoAccount{
				ChannelId:      1,
				Name:           "pref-error",
				ApiKey:         "user_pref_error",
				Status:         CommandGoAccountStatusError,
				QuotaAvailable: true,
			},
		},
		{
			name: "other_channel",
			preferred: &CommandGoAccount{
				ChannelId:      2,
				Name:           "pref-other-channel",
				ApiKey:         "user_pref_other",
				Status:         CommandGoAccountStatusActive,
				QuotaAvailable: true,
			},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			setupCommandGoAccountTestDB(t)

			rotationOldest := &CommandGoAccount{
				ChannelId:      1,
				Name:           "fallback-oldest",
				ApiKey:         "user_fb_oldest",
				Status:         CommandGoAccountStatusActive,
				QuotaAvailable: true,
				LastUsedAt:     100,
			}
			rotationNewer := &CommandGoAccount{
				ChannelId:      1,
				Name:           "fallback-newer",
				ApiKey:         "user_fb_newer",
				Status:         CommandGoAccountStatusActive,
				QuotaAvailable: true,
				LastUsedAt:     200,
			}
			require.NoError(t, DB.Create(rotationOldest).Error)
			require.NoError(t, DB.Create(rotationNewer).Error)
			require.NoError(t, DB.Create(tt.preferred).Error)

			selected, err := SelectCommandGoAccountPreferred(1, tt.preferred.Id)
			require.NoError(t, err)
			require.NotNil(t, selected)
			assert.Equal(t, rotationOldest.Id, selected.Id, "偏好账号不可用时必须回退到最久未用轮换")
			assert.NotEqual(t, tt.preferred.Id, selected.Id, "不得返回不可用的偏好账号")

			var refreshedPreferred CommandGoAccount
			require.NoError(t, DB.First(&refreshedPreferred, tt.preferred.Id).Error)
			assert.Equal(t, int64(0), refreshedPreferred.LastUsedAt, "不可用偏好账号不得被占用或推进游标")
		})
	}
}

// 偏好账号命中时同样推进 last_used_at 游标；该游标与轮换共享，保证公平性不被破坏。
func TestSelectCommandGoAccountPreferredHitAdvancesSharedCursor(t *testing.T) {
	setupCommandGoAccountTestDB(t)

	previousNow := commandGoNow
	fixed := time.Unix(1_700_000_000, 0)
	commandGoNow = func() time.Time { return fixed }
	t.Cleanup(func() { commandGoNow = previousNow })

	preferred := &CommandGoAccount{
		ChannelId:      1,
		Name:           "acct-preferred",
		ApiKey:         "user_cursor_p",
		Status:         CommandGoAccountStatusActive,
		QuotaAvailable: true,
		LastUsedAt:     100,
	}
	other := &CommandGoAccount{
		ChannelId:      1,
		Name:           "acct-other",
		ApiKey:         "user_cursor_o",
		Status:         CommandGoAccountStatusActive,
		QuotaAvailable: true,
		LastUsedAt:     200,
	}
	require.NoError(t, DB.Create(preferred).Error)
	require.NoError(t, DB.Create(other).Error)

	selected, err := SelectCommandGoAccountPreferred(1, preferred.Id)
	require.NoError(t, err)
	require.NotNil(t, selected)
	require.Equal(t, preferred.Id, selected.Id)
	assert.Equal(t, fixed.Unix(), selected.LastUsedAt, "偏好命中必须推进返回账号的游标")

	var refreshed CommandGoAccount
	require.NoError(t, DB.First(&refreshed, preferred.Id).Error)
	assert.Equal(t, fixed.Unix(), refreshed.LastUsedAt, "偏好命中必须落库推进 last_used_at")

	// 偏好账号游标已被推进到最新，下一次纯轮换必须选到另一个账号，证明两条路径共享游标。
	rotated, err := SelectCommandGoAccount(1)
	require.NoError(t, err)
	require.NotNil(t, rotated)
	assert.Equal(t, other.Id, rotated.Id, "偏好命中推进的游标必须参与轮换公平性")
}
