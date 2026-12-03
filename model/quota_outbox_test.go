package model

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/alicebob/miniredis/v2"
	"github.com/glebarez/sqlite"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupQuotaOutboxTest(t *testing.T) (*QuotaService, *miniredis.Miniredis, *gorm.DB) {
	t.Helper()
	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", name)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&User{}, &QuotaEventLedger{}))
	require.NoError(t, db.Create(&User{
		Id:       1,
		Username: "quota-test",
		Password: "password",
		Status:   1,
		Quota:    1000,
	}).Error)

	oldDB := DB
	oldRDB := common.RDB
	oldRedisEnabled := common.RedisEnabled
	DB = db
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	common.RDB = rdb
	common.RedisEnabled = true
	svc := NewQuotaService(db, rdb)

	t.Cleanup(func() {
		DB = oldDB
		common.RDB = oldRDB
		common.RedisEnabled = oldRedisEnabled
		_ = rdb.Close()
	})
	return svc, mr, db
}

func quotaUser(t *testing.T, db *gorm.DB) User {
	t.Helper()
	var user User
	require.NoError(t, db.First(&user, 1).Error)
	return user
}

func TestApplyEventsIdempotent(t *testing.T) {
	svc, _, db := setupQuotaOutboxTest(t)
	ctx := context.Background()
	event := QuotaEvent{
		EventID:           "evt-idempotent",
		UserID:            1,
		DeltaQuota:        -100,
		DeltaUsedQuota:    100,
		DeltaRequestCount: 1,
	}

	require.NoError(t, svc.ApplyEvents(ctx, 1, []QuotaEvent{event}))
	user := quotaUser(t, db)
	require.Equal(t, 900, user.Quota)
	require.Equal(t, 100, user.UsedQuota)
	require.Equal(t, 1, user.RequestCount)

	require.NoError(t, svc.ApplyEvents(ctx, 1, []QuotaEvent{event}))
	user = quotaUser(t, db)
	require.Equal(t, 900, user.Quota, "duplicate event must not deduct twice")
	require.Equal(t, 100, user.UsedQuota)
	require.Equal(t, 1, user.RequestCount)

	var ledger QuotaEventLedger
	require.NoError(t, db.Where("event_id = ?", event.EventID).First(&ledger).Error)
	require.Equal(t, 1, ledger.State)
	require.NotZero(t, ledger.AppliedAt)
}

func TestApplyEventsPartialAckLeavesLedgerApplied(t *testing.T) {
	svc, _, db := setupQuotaOutboxTest(t)
	ctx := context.Background()
	event := QuotaEvent{
		EventID:    "evt-partial-ack",
		UserID:     1,
		DeltaQuota: -50,
	}
	require.NoError(t, svc.ApplyEvents(ctx, 1, []QuotaEvent{event}))

	// Simulate COMMIT succeeded but XACK failed: there is a pending stream
	// message, while the ledger is already state=1.
	require.NoError(t, svc.rdb().XGroupCreateMkStream(ctx, svc.stream(), svc.group(), "0").Err())
	_, err := svc.rdb().XAdd(ctx, &redis.XAddArgs{
		Stream: svc.stream(),
		Values: map[string]interface{}{
			"event_id":            event.EventID,
			"state":               "reserved",
			"user_id":             "1",
			"delta_quota":         "-50",
			"delta_used_quota":    "0",
			"delta_request_count": "0",
			"instance_id":         "test",
			"created_at":          "1",
		},
	}).Result()
	require.NoError(t, err)
	_, err = svc.rdb().XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    svc.group(),
		Consumer: "test-consumer",
		Streams:  []string{svc.stream(), ">"},
		Count:    10,
	}).Result()
	require.NoError(t, err)

	require.NoError(t, svc.ResolvePending(ctx, 0))
	user := quotaUser(t, db)
	require.Equal(t, 950, user.Quota, "ledger state=1 must only ack, not update")

	pending, err := svc.rdb().XPendingExt(ctx, &redis.XPendingExtArgs{
		Stream: svc.stream(),
		Group:  svc.group(),
		Start:  "-",
		End:    "+",
		Count:  10,
	}).Result()
	require.NoError(t, err)
	require.Empty(t, pending)
}

func TestResolveReservedXADDFailAcksIntent(t *testing.T) {
	svc, mr, db := setupQuotaOutboxTest(t)
	ctx := context.Background()
	eventID := "evt-reserved-xadd-fail"

	require.NoError(t, svc.rdb().XGroupCreateMkStream(ctx, svc.stream(), svc.group(), "0").Err())
	intentID, err := svc.rdb().XAdd(ctx, &redis.XAddArgs{
		Stream: svc.stream(),
		Values: map[string]interface{}{
			"event_id":            eventID,
			"state":               "intent",
			"user_id":             "1",
			"delta_quota":         "-25",
			"delta_used_quota":    "0",
			"delta_request_count": "0",
			"instance_id":         "test",
			"created_at":          "1",
		},
	}).Result()
	require.NoError(t, err)
	_, err = svc.rdb().XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    svc.group(),
		Consumer: "test-consumer",
		Streams:  []string{svc.stream(), ">"},
		Count:    10,
	}).Result()
	require.NoError(t, err)

	// Simulate the Lua path where HSET reserved succeeded but XADD reserved
	// failed: hash is reserved, ZSET has the event, stream only has intent.
	require.NoError(t, svc.rdb().HSet(ctx, quotaEventKey(eventID), map[string]interface{}{
		"event_id":            eventID,
		"user_id":             "1",
		"delta_quota":         "-25",
		"delta_used_quota":    "0",
		"delta_request_count": "0",
		"instance_id":         "test",
		"created_at":          "1",
		"state":               "reserved",
		"deducted":            "1",
		"intent_stream_id":    intentID,
	}).Err())
	require.NoError(t, svc.rdb().ZAdd(ctx, QuotaReservedPendingKey, &redis.Z{
		Score:  float64(time.Now().Add(-time.Minute).Unix()),
		Member: eventID,
	}).Err())

	mr.FastForward(31 * time.Second)
	require.NoError(t, svc.ResolvePending(ctx, 30*time.Second))
	user := quotaUser(t, db)
	require.Equal(t, 975, user.Quota)

	var ledger QuotaEventLedger
	require.NoError(t, db.Where("event_id = ?", eventID).First(&ledger).Error)
	require.Equal(t, 1, ledger.State)

	pending, err := svc.rdb().XPendingExt(ctx, &redis.XPendingExtArgs{
		Stream: svc.stream(),
		Group:  svc.group(),
		Start:  "-",
		End:    "+",
		Count:  10,
	}).Result()
	require.NoError(t, err)
	require.Empty(t, pending, "intent PEL entry must be acknowledged")
	require.False(t, mr.Exists(QuotaReservedPendingKey))
}

func TestResolveDeductingGoesManual(t *testing.T) {
	svc, _, db := setupQuotaOutboxTest(t)
	ctx := context.Background()
	eventID := "evt-deducting"

	// The balance was already deducted by DECRBY, but HSET reserved failed and
	// compensation also failed: hash stays deducting, no ledger row.
	require.NoError(t, svc.rdb().HSet(ctx, quotaEventKey(eventID), map[string]interface{}{
		"event_id":            eventID,
		"user_id":             "1",
		"delta_quota":         "-10",
		"delta_used_quota":    "0",
		"delta_request_count": "0",
		"instance_id":         "test",
		"created_at":          "1",
		"state":               "deducting",
		"deducted":            "0",
	}).Err())
	require.NoError(t, svc.rdb().ZAdd(ctx, QuotaReservedPendingKey, &redis.Z{
		Score:  float64(time.Now().Add(-time.Minute).Unix()),
		Member: eventID,
	}).Err())

	require.NoError(t, svc.ResolvePending(ctx, 30*time.Second))
	user := quotaUser(t, db)
	require.Equal(t, 1000, user.Quota, "uncertain event must not be auto-applied")

	var ledger QuotaEventLedger
	err := db.Where("event_id = ?", eventID).First(&ledger).Error
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	require.True(t, svc.rdb().ZScore(ctx, QuotaManualPendingKey, eventID).Val() >= 0)
}

func TestApplyEventsUserMismatch(t *testing.T) {
	svc, _, db := setupQuotaOutboxTest(t)
	ctx := context.Background()
	event := QuotaEvent{
		EventID:    "evt-other-user",
		UserID:     2,
		DeltaQuota: -10,
	}
	err := svc.ApplyEvents(ctx, 1, []QuotaEvent{event})
	require.Error(t, err)
	require.Contains(t, err.Error(), "belongs to user")

	user := quotaUser(t, db)
	require.Equal(t, 1000, user.Quota)
	var count int64
	require.NoError(t, db.Model(&QuotaEventLedger{}).Count(&count).Error)
	require.Zero(t, count)
}

func TestApplyEventsZeroDelta(t *testing.T) {
	svc, _, db := setupQuotaOutboxTest(t)
	ctx := context.Background()
	event := QuotaEvent{
		EventID: "evt-zero",
		UserID:  1,
	}
	require.NoError(t, svc.ApplyEvents(ctx, 1, []QuotaEvent{event}))

	var ledger QuotaEventLedger
	require.NoError(t, db.Where("event_id = ?", event.EventID).First(&ledger).Error)
	require.Equal(t, 1, ledger.State)
	user := quotaUser(t, db)
	require.Equal(t, 1000, user.Quota)
}

func TestAckFiltersAndAcceptsUnknownIDs(t *testing.T) {
	svc, _, _ := setupQuotaOutboxTest(t)
	ctx := context.Background()
	require.NoError(t, svc.Ack(ctx, nil))
	require.NoError(t, svc.Ack(ctx, []string{"", "  "}))
	// XACK of a business event id or an unknown stream id returns 0, not an
	// error. This guards against accidentally passing event_id to XACK.
	require.NoError(t, svc.Ack(ctx, []string{"evt-not-a-stream-id"}))
}

func TestReserveEventDeductsAndIndexes(t *testing.T) {
	svc, mr, db := setupQuotaOutboxTest(t)
	ctx := context.Background()
	require.NoError(t, svc.rdb().HSet(ctx, getUserCacheKey(1), map[string]interface{}{
		"Id":          "1",
		"CacheSchema": fmt.Sprint(userCacheSchemaVersion),
		"Quota":       "1000",
		"AuthVersion": "1",
	}).Err())

	event := QuotaEvent{
		EventID:           "evt-reserve",
		UserID:            1,
		DeltaQuota:        -20,
		DeltaUsedQuota:    20,
		DeltaRequestCount: 1,
	}
	eventID, err := svc.ReserveEvent(ctx, event)
	require.NoError(t, err)
	require.Equal(t, event.EventID, eventID)

	cached, err := svc.rdb().HGet(ctx, getUserCacheKey(1), "Quota").Result()
	require.NoError(t, err)
	require.Equal(t, "980", cached)
	members, err := mr.ZMembers(QuotaReservedPendingKey)
	require.NoError(t, err)
	require.Equal(t, []string{event.EventID}, members)

	streams, err := svc.rdb().XRange(ctx, svc.stream(), "-", "+").Result()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(streams), 2, "intent and reserved events must exist")
	_ = db
}

func TestNormalizeQuotaEventsDeterministic(t *testing.T) {
	events := []QuotaEvent{
		{EventID: "event-c", UserID: 1, DeltaQuota: -3},
		{EventID: "event-a", UserID: 1, DeltaQuota: -1},
		{EventID: "event-b", UserID: 1, DeltaQuota: -2},
		{EventID: "event-a", UserID: 1, DeltaQuota: -1},
	}

	normalized, ids, err := normalizeQuotaEvents(1, events)
	require.NoError(t, err)
	require.Equal(t, []string{"event-a", "event-b", "event-c"}, ids)
	require.Len(t, normalized, 3)
	for i, id := range ids {
		require.Equal(t, id, normalized[i].EventID)
	}
}

func TestTryReserveUserQuotaOutbox(t *testing.T) {
	svc, mr, db := setupQuotaOutboxTest(t)
	old := common.QuotaOutboxEnabled
	common.QuotaOutboxEnabled = true
	t.Cleanup(func() { common.QuotaOutboxEnabled = old })

	ctx := context.Background()
	require.NoError(t, svc.rdb().HSet(ctx, getUserCacheKey(1), map[string]interface{}{
		"Id":          "1",
		"CacheSchema": fmt.Sprint(userCacheSchemaVersion),
		"Quota":       "1000",
		"AuthVersion": "1",
	}).Err())

	reserved, err := TryReserveUserQuota(1, 30)
	require.NoError(t, err)
	require.True(t, reserved)
	quota, err := svc.rdb().HGet(ctx, getUserCacheKey(1), "Quota").Result()
	require.NoError(t, err)
	require.Equal(t, "970", quota)

	reserved, err = TryReserveUserQuota(1, 1000)
	require.NoError(t, err)
	require.False(t, reserved)

	// The reservation is durable in Redis; the resolver must be the only
	// writer of the user row.
	members, err := mr.ZMembers(QuotaReservedPendingKey)
	require.NoError(t, err)
	require.Len(t, members, 1)
	require.NoError(t, svc.ResolvePending(ctx, 0))
	user := quotaUser(t, db)
	require.Equal(t, 970, user.Quota)
}
