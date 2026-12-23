package model

import (
	"errors"
	"strconv"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func useChannelRoutingCache(t *testing.T, channels ...Channel) {
	t.Helper()
	useSpeedProtectionDB(t)
	sqlDB, err := DB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { assert.NoError(t, sqlDB.Close()) })
	require.NoError(t, DB.AutoMigrate(&ChannelRPMUsage{}))

	previousMemory := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = true
	channelSyncLock.Lock()
	oldIndex, oldChannels := group2model2channels, channelsIDM
	oldConfigs, oldFallback := channel2advancedCustomConfig, fallbackChannelIDSet
	channelSyncLock.Unlock()
	t.Cleanup(func() {
		channelSyncLock.Lock()
		group2model2channels, channelsIDM = oldIndex, oldChannels
		channel2advancedCustomConfig, fallbackChannelIDSet = oldConfigs, oldFallback
		channelSyncLock.Unlock()
		common.MemoryCacheEnabled = previousMemory
	})

	var abilities []Ability
	for i := range channels {
		ch := &channels[i]
		ch.Id = i + 1
		ch.Status = common.ChannelStatusEnabled
		if ch.Group == "" {
			ch.Group = "default"
		}
		for _, group := range ch.GetGroups() {
			abilities = append(abilities, Ability{Group: group, Model: ch.Models, ChannelId: ch.Id, Enabled: true})
		}
	}
	require.NoError(t, DB.CreateInBatches(channels, 25).Error)
	require.NoError(t, DB.CreateInBatches(abilities, 50).Error)
	InitChannelCache()
}

type routeQueryCounts struct {
	capacity, speed, other, writes int
}

func countRouteQueries(t *testing.T) *routeQueryCounts {
	t.Helper()
	counts := &routeQueryCounts{}
	require.NoError(t, DB.Callback().Query().After("gorm:query").Register("test:count_route_queries", func(tx *gorm.DB) {
		assert.LessOrEqual(t, len(tx.Statement.Vars), 999)
		switch tx.Statement.Table {
		case DB.NamingStrategy.TableName("ChannelRPMUsage"):
			counts.capacity++
		case DB.NamingStrategy.TableName("SpeedProtectionState"):
			counts.speed++
		default:
			counts.other++
		}
	}))
	recordWrite := func(*gorm.DB) { counts.writes++ }
	require.NoError(t, DB.Callback().Create().Before("gorm:create").Register("test:route_insert", recordWrite))
	require.NoError(t, DB.Callback().Update().Before("gorm:update").Register("test:route_update", recordWrite))
	require.NoError(t, DB.Callback().Delete().Before("gorm:delete").Register("test:route_delete", recordWrite))
	return counts
}

const protectedRouteSettings = `{"speed_protection_enabled":true,"speed_protection_groups":[" default "]}`
const limitedProtectedRouteSettings = `{"channel_concurrency_limit":1,"channel_rpm_limit":4,"speed_protection_enabled":true,"speed_protection_groups":["default"]}`

func TestCachedChannelSelectionBatchQueries(t *testing.T) {
	for _, tc := range []struct {
		size int
		want routeQueryCounts
	}{
		{5, routeQueryCounts{capacity: 1, speed: 1}},
		{1001, routeQueryCounts{capacity: 3, speed: 2}},
	} {
		size := tc.size
		channels := make([]Channel, size)
		for i := range channels {
			channels[i] = Channel{Models: "m", OtherSettings: limitedProtectedRouteSettings, Priority: common.GetPointer(int64(1))}
		}
		channels[size-1].Priority = common.GetPointer(int64(0))
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			useChannelRoutingCache(t, channels...)
			// The first channel remains full across window resets. Only the last
			// channel has neither a full counter nor a kick in the requested group.
			require.NoError(t, DB.Create(&ChannelRPMUsage{ChannelID: 1, WindowStart: 1, ConcurrencyCount: 1}).Error)
			states := []SpeedProtectionState{{ChannelID: size, Group: "other", Kicked: true}}
			for id := 2; id < size; id++ {
				states = append(states, SpeedProtectionState{ChannelID: id, Group: "default", Kicked: true})
			}
			require.NoError(t, DB.CreateInBatches(states, 50).Error)
			counts := countRouteQueries(t)
			got, err := GetRandomSatisfiedChannel("default", "m", 0, "")
			require.NoError(t, err)
			require.NotNil(t, got)
			assert.Equal(t, size, got.Id)
			assert.Equal(t, tc.want, *counts)
		})
	}
}

func TestCachedChannelSelectionReadOnly(t *testing.T) {
	useChannelRoutingCache(t,
		Channel{Models: "plain"},
		Channel{Models: "malformed", OtherSettings: "{"},
		Channel{Models: "legacy", OtherSettings: `{"channel_rpm_limit":1}`},
		Channel{Models: "protected", Group: "default,other", OtherSettings: protectedRouteSettings},
		Channel{Models: "both", OtherSettings: limitedProtectedRouteSettings},
		Channel{Models: "full", OtherSettings: limitedProtectedRouteSettings},
		Channel{Models: "invalid-limit", OtherSettings: `{"channel_concurrency_limit":10001,"channel_rpm_limit":1}`},
	)
	require.NoError(t, DB.Create(&ChannelRPMUsage{ChannelID: 6, ConcurrencyCount: 1}).Error)
	require.NoError(t, DB.Create(&[]SpeedProtectionState{
		{ChannelID: 4, Group: "default", Kicked: true},
		{ChannelID: 4, Group: "other", Kicked: true},
		{ChannelID: 5, Group: "default", Kicked: true, Active: true},
	}).Error)
	counts := countRouteQueries(t)
	for _, tc := range []struct {
		group, model string
		wantID       int
		queries      routeQueryCounts
	}{
		{"default", "plain", 1, routeQueryCounts{}},
		{"default", "malformed", 2, routeQueryCounts{}},
		{"default", "legacy", 3, routeQueryCounts{capacity: 1}},
		{"default", "protected", 0, routeQueryCounts{speed: 1}},
		{"other", "protected", 4, routeQueryCounts{}},
		{"default", "both", 5, routeQueryCounts{capacity: 1, speed: 1}},
		{"default", "full", 0, routeQueryCounts{capacity: 1}},
		{"default", "invalid-limit", 7, routeQueryCounts{}},
	} {
		t.Run(tc.group+"/"+tc.model, func(t *testing.T) {
			*counts = routeQueryCounts{}
			got, err := GetRandomSatisfiedChannel(tc.group, tc.model, 0, "")
			require.NoError(t, err)
			if tc.wantID == 0 {
				assert.Nil(t, got)
			} else {
				require.NotNil(t, got)
				assert.Equal(t, tc.wantID, got.Id)
			}
			assert.Equal(t, tc.queries, *counts)
		})
	}
	malformed, err := CacheGetChannel(2)
	require.NoError(t, err)
	assert.Zero(t, GetChannelConcurrencyLimit(malformed))
	kicked, err := IsSpeedProtectionChannelKicked(malformed, "default")
	require.NoError(t, err)
	assert.False(t, kicked)
	assert.Equal(t, "{", malformed.OtherSettings)
	legacy, err := CacheGetChannel(3)
	require.NoError(t, err)
	ok, err := ChannelHasRPMCapacity(legacy, 123)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Zero(t, counts.writes)
	var rows int64
	require.NoError(t, DB.Model(&ChannelRPMUsage{}).Where("channel_id = ?", legacy.Id).Count(&rows).Error)
	assert.Zero(t, rows)
}

func TestCachedChannelSelectionRoutingRules(t *testing.T) {
	const exact, normalized = "gpt-4o-gizmo-test", "gpt-4o-gizmo-*"
	const path = "/v1/responses"
	custom := Channel{Models: normalized, Type: constant.ChannelTypeAdvancedCustom, Priority: common.GetPointer(int64(60))}
	custom.SetOtherSettings(dto.ChannelOtherSettings{AdvancedCustom: &dto.AdvancedCustomConfig{
		Routes: []dto.AdvancedCustomRoute{{IncomingPath: path, Models: []string{exact}}},
	}})
	useChannelRoutingCache(t,
		Channel{Models: exact, OtherSettings: `{"channel_rpm_limit":1}`},
		Channel{Models: normalized, Type: constant.ChannelTypeOpencode, Priority: common.GetPointer(int64(90)), OtherSettings: `{"channel_concurrency_limit":1}`},
		Channel{Models: normalized, Type: constant.ChannelTypeCommand, Priority: common.GetPointer(int64(89))},
		Channel{Models: normalized, Type: constant.ChannelTypeCommandGo, Priority: common.GetPointer(int64(88))},
		Channel{Models: normalized, Priority: common.GetPointer(int64(80))},
		Channel{Models: normalized, Priority: common.GetPointer(int64(70))},
		custom,
		Channel{Models: normalized, Priority: common.GetPointer(int64(50)), FallbackSequence: "5"},
		Channel{Models: normalized, Priority: common.GetPointer(int64(50)), Weight: common.GetPointer(uint(1))},
		Channel{Models: normalized, Priority: common.GetPointer(int64(10))},
	)
	first, err := GetRandomSatisfiedChannel("default", exact, 0, path)
	require.NoError(t, err)
	require.NotNil(t, first)
	assert.Equal(t, 1, first.Id)
	require.NoError(t, DB.Create(&[]ChannelRPMUsage{{ChannelID: 1, ConcurrencyCount: 1}, {ChannelID: 2, ConcurrencyCount: 1}}).Error)
	counts := countRouteQueries(t)
	attempted := map[int]struct{}{6: {}}
	for _, tc := range []struct {
		name      string
		ordinary  bool
		tried     map[int]struct{}
		path      string
		retry, id int
	}{
		{"provider ignores ordinary concurrency", false, nil, path, 0, 2},
		{"skip providers and fallback", true, nil, path, 0, 6},
		{"check path against original model", true, attempted, path, 0, 7},
		{"skip incompatible path", true, attempted, "/v1/messages", 0, 9},
		{"next priority and only positive weight", true, attempted, path, 1, 9},
		{"clamp retry to last priority", true, attempted, path, 99, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			*counts = routeQueryCounts{}
			selectChannel := GetRandomSatisfiedChannelWithAttempted
			if tc.ordinary {
				selectChannel = GetRandomSatisfiedOrdinaryChannelWithAttempted
			}
			got, err := selectChannel("default", exact, tc.retry, tc.path, tc.tried)
			require.NoError(t, err)
			require.NotNil(t, got)
			assert.Equal(t, tc.id, got.Id)
			assert.Equal(t, routeQueryCounts{capacity: 1}, *counts)
		})
	}
}

func TestCachedChannelSelectionRevalidatesDuringQuery(t *testing.T) {
	for _, tc := range []struct {
		name, settings string
		update         func(*testing.T)
	}{
		{"disable during speed check", protectedRouteSettings, func(*testing.T) {
			CacheUpdateChannelStatus(1, common.ChannelStatusManuallyDisabled)
		}},
		{"enable protection during capacity check", `{"channel_concurrency_limit":1}`, func(t *testing.T) {
			assert.NoError(t, DB.Create(&SpeedProtectionState{ChannelID: 1, Group: "default", Kicked: true}).Error)
			CacheUpdateChannel(&Channel{Id: 1, Status: common.ChannelStatusEnabled, Group: "default", Models: "m", Priority: common.GetPointer(int64(1)), OtherSettings: protectedRouteSettings})
		}},
		{"refresh after kick with identical settings", protectedRouteSettings, func(t *testing.T) {
			assert.NoError(t, DB.Create(&SpeedProtectionState{ChannelID: 1, Group: "default", Kicked: true}).Error)
			InitChannelCache()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useChannelRoutingCache(t,
				Channel{Models: "m", Priority: common.GetPointer(int64(1)), OtherSettings: tc.settings},
				Channel{Models: "m"},
			)
			started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			first := true
			require.NoError(t, DB.Callback().Query().After("gorm:query").Register("test:pause_route_query", func(*gorm.DB) {
				if first {
					first = false
					close(started)
					<-release
				}
			}))
			var got *Channel
			var err error
			go func() {
				defer close(done)
				got, err = GetRandomSatisfiedChannel("default", "m", 0, "")
			}()
			select {
			case <-done:
				require.FailNow(t, "selection returned before the availability query")
			case <-started:
			}
			// Probe before calling the real writer so a regression fails without
			// leaving the query and the writer waiting on each other.
			if assert.True(t, channelSyncLock.TryLock(), "query blocked cache writes") {
				channelSyncLock.Unlock()
				tc.update(t)
			}
			close(release)
			<-done
			require.NoError(t, err)
			require.NotNil(t, got)
			assert.Equal(t, 2, got.Id)
		})
	}
}

func TestCachedChannelSelectionPropagatesQueryErrors(t *testing.T) {
	for _, table := range []string{"ChannelRPMUsage", "SpeedProtectionState"} {
		t.Run(table, func(t *testing.T) {
			useChannelRoutingCache(t,
				Channel{Models: "m", OtherSettings: limitedProtectedRouteSettings},
				Channel{Models: "m"},
			)
			failure := errors.New("availability query failed")
			require.NoError(t, DB.Callback().Query().Before("gorm:query").Register("test:fail_route_query", func(tx *gorm.DB) {
				if tx.Statement.Table == DB.NamingStrategy.TableName(table) {
					tx.AddError(failure)
				}
			}))
			got, err := GetRandomSatisfiedChannel("default", "m", 0, "")
			assert.ErrorIs(t, err, failure)
			assert.Nil(t, got)
		})
	}
}
