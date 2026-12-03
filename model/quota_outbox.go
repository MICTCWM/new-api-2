package model

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/go-redis/redis/v8"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// QuotaOutboxStream is the Redis Stream that carries quota intents and
	// reserved events. It is intentionally a single stream so a consumer group
	// can fan work out across gateway instances.
	QuotaOutboxStream = "quota:outbox"
	// QuotaOutboxGroup is the consumer group used by quota appliers.
	QuotaOutboxGroup = "quota-applier"
	// QuotaReservedPendingKey indexes reserved events by reservation time. The
	// normal path never scans all event hashes.
	QuotaReservedPendingKey = "quota:reserved_pending"
	// QuotaManualPendingKey holds events that need an operator because Redis
	// could not prove whether the balance change was applied.
	QuotaManualPendingKey = "quota:manual_pending"

	quotaEventKeyPrefix = "quota:event:"

	quotaEventHashTTL = 7 * 24 * time.Hour
)

var (
	// ErrQuotaInsufficient means the cached wallet balance was not enough.
	ErrQuotaInsufficient = errors.New("quota insufficient")
	// ErrQuotaCacheMiss means the user cache hash was missing or stale; the
	// caller should hydrate it and retry.
	ErrQuotaCacheMiss = errors.New("quota cache miss")
	// ErrQuotaOutboxUncertain means DECRBY may have succeeded but the event
	// hash could not be marked reserved, and compensation also failed. The
	// event needs manual reconciliation; callers must not fall back to a
	// database deduction, or the user would be charged twice.
	ErrQuotaOutboxUncertain = errors.New("quota outbox uncertain")
	// ErrQuotaOutboxDegraded means the reservation is durable in Redis but the
	// reserved stream event or its ZSET index could not be written. The
	// reservation must be treated as successful; the resolver will finish it.
	ErrQuotaOutboxDegraded = errors.New("quota outbox degraded")
)

// QuotaEvent is one idempotent unit of wallet accounting. DeltaQuota is
// negative for a deduction and positive for a refund. DeltaUsedQuota and
// DeltaRequestCount are positive increments.
type QuotaEvent struct {
	EventID           string `json:"event_id"`
	UserID            int64  `json:"user_id"`
	DeltaQuota        int64  `json:"delta_quota"`
	DeltaUsedQuota    int64  `json:"delta_used_quota"`
	DeltaRequestCount int64  `json:"delta_request_count"`
	InstanceID        string `json:"instance_id"`
	CreatedAt         int64  `json:"created_at"`
}

// QuotaEventLedger is the durable idempotency ledger. The event_id primary key
// is the only correctness boundary; a batch is just an aggregation.
type QuotaEventLedger struct {
	EventID           string `json:"event_id" gorm:"column:event_id;type:varchar(64);primaryKey"`
	UserID            int64  `json:"user_id" gorm:"column:user_id;not null;index:idx_quota_ledger_user_state,priority:1"`
	DeltaQuota        int64  `json:"delta_quota" gorm:"column:delta_quota;not null"`
	DeltaUsedQuota    int64  `json:"delta_used_quota" gorm:"column:delta_used_quota;not null"`
	DeltaRequestCount int64  `json:"delta_request_count" gorm:"column:delta_request_count;not null"`
	State             int    `json:"state" gorm:"column:state;not null;default:0;index:idx_quota_ledger_user_state,priority:2"`
	InstanceID        string `json:"instance_id" gorm:"column:instance_id;type:varchar(64);not null;default:''"`
	CreatedAt         int64  `json:"created_at" gorm:"column:created_at;not null;default:0"`
	AppliedAt         int64  `json:"applied_at" gorm:"column:applied_at;not null;default:0"`
}

func (QuotaEventLedger) TableName() string {
	return "quota_event_ledger"
}

// QuotaService owns the Redis outbox and the MySQL ledger. It is safe to
// construct more than one per process; all correctness comes from event_id and
// the ledger, not from process local state.
type QuotaService struct {
	DB       *gorm.DB
	RDB      *redis.Client
	Stream   string
	Group    string
	Consumer string
}

func NewQuotaService(db *gorm.DB, rdb *redis.Client) *QuotaService {
	return &QuotaService{
		DB:       db,
		RDB:      rdb,
		Stream:   QuotaOutboxStream,
		Group:    QuotaOutboxGroup,
		Consumer: quotaConsumerName(),
	}
}

func quotaConsumerName() string {
	if common.NodeName != "" {
		return "quota-applier-" + common.NodeName
	}
	// A per-process suffix keeps two gateway instances from sharing one
	// consumer name and stranding each other's PEL entries.
	return "quota-applier-" + uuid.NewString()
}

func (s *QuotaService) db() *gorm.DB {
	if s != nil && s.DB != nil {
		return s.DB
	}
	return DB
}

func (s *QuotaService) rdb() *redis.Client {
	if s != nil && s.RDB != nil {
		return s.RDB
	}
	return common.RDB
}

func (s *QuotaService) stream() string {
	if s != nil && s.Stream != "" {
		return s.Stream
	}
	return QuotaOutboxStream
}

func (s *QuotaService) group() string {
	if s != nil && s.Group != "" {
		return s.Group
	}
	return QuotaOutboxGroup
}

func (s *QuotaService) consumer() string {
	if s != nil && s.Consumer != "" {
		return s.Consumer
	}
	return quotaConsumerName()
}

func quotaEventKey(eventID string) string {
	return quotaEventKeyPrefix + eventID
}

// ReserveEvent atomically checks the cached wallet, writes an intent event,
// deducts the cached balance, then writes a reserved event and a time index.
// The Lua script is the only place where the three Redis writes are ordered.
func (s *QuotaService) ReserveEvent(ctx context.Context, ev QuotaEvent) (string, error) {
	if !common.RedisEnabled || s.rdb() == nil {
		return "", errors.New("redis is not enabled")
	}
	if ev.UserID <= 0 {
		return "", errors.New("invalid user id")
	}
	if ev.EventID == "" {
		ev.EventID = uuid.NewString()
	}
	if ev.InstanceID == "" {
		ev.InstanceID = common.NodeName
	}
	if ev.CreatedAt == 0 {
		ev.CreatedAt = common.GetTimestamp()
	}
	eventID := ev.EventID

	run := func() (int64, error) {
		return s.rdb().Eval(ctx, quotaOutboxReserveScript, []string{
			getUserCacheKey(int(ev.UserID)),
			s.stream(),
			quotaEventKey(eventID),
			QuotaReservedPendingKey,
			QuotaManualPendingKey,
		},
			eventID,
			ev.UserID,
			ev.DeltaQuota,
			ev.DeltaUsedQuota,
			ev.DeltaRequestCount,
			ev.InstanceID,
			ev.CreatedAt,
			userCacheSchemaVersion,
		).Int64()
	}

	result, err := run()
	if err != nil {
		return "", err
	}
	if result == -1 {
		// Cache miss is recoverable: hydrate from the database once, then retry.
		if _, hydrateErr := GetUserCache(int(ev.UserID)); hydrateErr != nil {
			return "", ErrQuotaCacheMiss
		}
		result, err = run()
		if err != nil {
			return "", err
		}
	}

	switch result {
	case 1:
		return eventID, nil
	case 0:
		return "", ErrQuotaInsufficient
	case -1:
		return "", ErrQuotaCacheMiss
	case -2:
		return "", errors.New("quota outbox: intent XADD failed")
	case -3:
		return "", errors.New("quota outbox: balance deduction failed")
	case -4:
		return "", errors.New("quota outbox: reservation mark failed after compensation")
	case -5:
		return eventID, ErrQuotaOutboxUncertain
	case -6, -7:
		// The money is already deducted and the event hash is reserved. Treat
		// this as a successful reservation with a degraded index; do not let
		// the caller fall back to a database deduction.
		return eventID, ErrQuotaOutboxDegraded
	default:
		return "", fmt.Errorf("quota outbox: unexpected reserve result %d", result)
	}
}

// ApplyEvents applies a batch for one user. The transaction is:
//  1. insert ledger rows with ON CONFLICT DO NOTHING
//  2. verify every event_id exists for this user
//  3. lock the user row, sum only unapplied ledger rows
//  4. update users, mark ledger rows applied
//
// A duplicate event is a no-op. The caller owns XACK and must only acknowledge
// stream message IDs after this function returns nil.
func (s *QuotaService) ApplyEvents(ctx context.Context, userID int64, events []QuotaEvent) error {
	db := s.db()
	if db == nil {
		return errors.New("database is not initialized")
	}
	if len(events) == 0 {
		return nil
	}

	normalized, ids, err := normalizeQuotaEvents(userID, events)
	if err != nil {
		return err
	}

	rows := make([]QuotaEventLedger, 0, len(normalized))
	for _, ev := range normalized {
		createdAt := ev.CreatedAt
		if createdAt == 0 {
			createdAt = common.GetTimestamp()
		}
		instanceID := ev.InstanceID
		if instanceID == "" {
			instanceID = common.NodeName
		}
		rows = append(rows, QuotaEventLedger{
			EventID:           ev.EventID,
			UserID:            ev.UserID,
			DeltaQuota:        ev.DeltaQuota,
			DeltaUsedQuota:    ev.DeltaUsedQuota,
			DeltaRequestCount: ev.DeltaRequestCount,
			State:             0,
			InstanceID:        instanceID,
			CreatedAt:         createdAt,
		})
	}

	tx := db.WithContext(ctx).Begin()
	if tx.Error != nil {
		return tx.Error
	}
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
			panic(r)
		}
	}()

	if err := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "event_id"}},
		DoNothing: true,
	}).Create(&rows).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("insert quota ledger: %w", err)
	}

	var ledgerCount int64
	if err := tx.Model(&QuotaEventLedger{}).
		Where("user_id = ? AND event_id IN ?", userID, ids).
		Distinct("event_id").
		Count(&ledgerCount).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("verify quota ledger: %w", err)
	}
	if ledgerCount != int64(len(ids)) {
		tx.Rollback()
		return fmt.Errorf("quota ledger missing events: got %d want %d", ledgerCount, len(ids))
	}

	var userRow struct {
		ID int64 `gorm:"column:id"`
	}
	if err := tx.Table("users").
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id").
		Where("id = ?", userID).
		Take(&userRow).Error; err != nil {
		tx.Rollback()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("quota ledger user %d not found", userID)
		}
		return fmt.Errorf("lock quota user: %w", err)
	}

	var sums struct {
		DeltaQuota        int64 `gorm:"column:delta_quota"`
		DeltaUsedQuota    int64 `gorm:"column:delta_used_quota"`
		DeltaRequestCount int64 `gorm:"column:delta_request_count"`
	}
	if err := tx.Model(&QuotaEventLedger{}).
		Select("COALESCE(SUM(delta_quota), 0) AS delta_quota, COALESCE(SUM(delta_used_quota), 0) AS delta_used_quota, COALESCE(SUM(delta_request_count), 0) AS delta_request_count").
		Where("user_id = ? AND event_id IN ? AND state = 0", userID, ids).
		Scan(&sums).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("sum quota deltas: %w", err)
	}

	if sums.DeltaQuota != 0 || sums.DeltaUsedQuota != 0 || sums.DeltaRequestCount != 0 {
		updates := map[string]any{}
		if sums.DeltaQuota != 0 {
			updates["quota"] = gorm.Expr("quota + ?", sums.DeltaQuota)
		}
		if sums.DeltaUsedQuota != 0 {
			updates["used_quota"] = gorm.Expr("used_quota + ?", sums.DeltaUsedQuota)
		}
		if sums.DeltaRequestCount != 0 {
			updates["request_count"] = gorm.Expr("request_count + ?", sums.DeltaRequestCount)
		}
		if err := tx.Model(&User{}).Where("id = ?", userID).Updates(updates).Error; err != nil {
			tx.Rollback()
			return fmt.Errorf("update user quota: %w", err)
		}
	}

	if err := tx.Model(&QuotaEventLedger{}).
		Where("user_id = ? AND event_id IN ? AND state = 0", userID, ids).
		Updates(map[string]any{
			"state":      1,
			"applied_at": common.GetTimestamp(),
		}).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("mark quota ledger applied: %w", err)
	}

	if err := tx.Commit().Error; err != nil {
		return fmt.Errorf("commit quota ledger: %w", err)
	}
	return nil
}

// Ack acknowledges stream message IDs, not business event IDs. Empty IDs are
// ignored; Redis XACK returns 0 for an already-acknowledged or unknown message,
// which is not an error.
func (s *QuotaService) Ack(ctx context.Context, streamIDs []string) error {
	ids := make([]string, 0, len(streamIDs))
	for _, id := range streamIDs {
		if strings.TrimSpace(id) != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if s.rdb() == nil {
		return errors.New("redis is not initialized")
	}
	if err := s.rdb().XAck(ctx, s.stream(), s.group(), ids...).Err(); err != nil {
		return fmt.Errorf("xack quota outbox: %w", err)
	}
	return nil
}

// RunConsumer consumes reserved events and applies them in per-user batches.
// Intent and canceled events are deliberately left for ResolvePending.
func (s *QuotaService) RunConsumer(ctx context.Context) error {
	if s.rdb() == nil {
		return errors.New("redis is not initialized")
	}
	if err := s.rdb().XGroupCreateMkStream(ctx, s.stream(), s.group(), "0").Err(); err != nil &&
		!strings.Contains(err.Error(), "BUSYGROUP") {
		return fmt.Errorf("create quota consumer group: %w", err)
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		streams, err := s.rdb().XReadGroup(ctx, &redis.XReadGroupArgs{
			Group:    s.group(),
			Consumer: s.consumer(),
			Streams:  []string{s.stream(), ">"},
			Count:    100,
			Block:    time.Second,
		}).Result()
		if err == redis.Nil {
			continue
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			common.SysLog(fmt.Sprintf("quota outbox consumer read failed: %s", err.Error()))
			time.Sleep(time.Second)
			continue
		}
		for _, stream := range streams {
			s.applyStreamMessages(ctx, stream.Messages)
		}
	}
}

func (s *QuotaService) applyStreamMessages(ctx context.Context, messages []redis.XMessage) {
	type batch struct {
		events    []QuotaEvent
		streamIDs []string
	}
	batches := make(map[int64]*batch)
	for _, msg := range messages {
		ev, state, err := quotaEventFromValues(msg.Values)
		if err != nil {
			common.SysError(fmt.Sprintf("quota outbox invalid message %s: %s", msg.ID, err.Error()))
			continue
		}
		if state != "reserved" {
			// Intent and canceled events stay in PEL for the resolver.
			continue
		}
		b := batches[ev.UserID]
		if b == nil {
			b = &batch{}
			batches[ev.UserID] = b
		}
		b.events = append(b.events, ev)
		b.streamIDs = append(b.streamIDs, msg.ID)
	}

	for userID, b := range batches {
		if err := s.ApplyEvents(ctx, userID, b.events); err != nil {
			common.SysError(fmt.Sprintf("quota outbox apply user %d failed: %s", userID, err.Error()))
			continue
		}
		if err := s.Ack(ctx, b.streamIDs); err != nil {
			common.SysError(fmt.Sprintf("quota outbox ack user %d failed: %s", userID, err.Error()))
		}
		for _, ev := range b.events {
			s.expireEventHash(ctx, ev.EventID)
		}
	}
}

// ResolvePending performs one resolver pass: first the ZSET of reserved events
// whose reserved stream event or index may be missing, then older PEL entries.
// It never scans all quota event keys.
func (s *QuotaService) ResolvePending(ctx context.Context, olderThan time.Duration) error {
	if s.rdb() == nil {
		return errors.New("redis is not initialized")
	}
	cutoff := time.Now().Add(-olderThan).Unix()

	eventIDs, err := s.rdb().ZRangeByScore(ctx, QuotaReservedPendingKey, &redis.ZRangeBy{
		Min:    "0",
		Max:    strconv.FormatInt(cutoff, 10),
		Offset: 0,
		Count:  100,
	}).Result()
	if err != nil {
		return fmt.Errorf("read quota reserved index: %w", err)
	}
	for _, eventID := range eventIDs {
		s.resolveReservedEvent(ctx, eventID)
	}

	if err := s.resolvePendingMessages(ctx, olderThan); err != nil {
		return err
	}
	return nil
}

func (s *QuotaService) resolveReservedEvent(ctx context.Context, eventID string) {
	values, err := s.rdb().HGetAll(ctx, quotaEventKey(eventID)).Result()
	if err != nil {
		common.SysError(fmt.Sprintf("quota outbox read event hash %s failed: %s", eventID, err.Error()))
		return
	}
	if len(values) == 0 {
		// Hash expired or was removed; the ZSET member is stale.
		_ = s.rdb().ZRem(ctx, QuotaReservedPendingKey, eventID).Err()
		return
	}

	ev, state, err := quotaEventFromValues(stringValuesToAny(values))
	if err != nil {
		common.SysError(fmt.Sprintf("quota outbox invalid event hash %s: %s", eventID, err.Error()))
		return
	}

	switch state {
	case "reserved":
		if values["deducted"] != "1" {
			s.moveToManual(ctx, eventID)
			return
		}
		if err := s.ApplyEvents(ctx, ev.UserID, []QuotaEvent{ev}); err != nil {
			common.SysError(fmt.Sprintf("quota outbox resolver apply %s failed: %s", eventID, err.Error()))
			return
		}
		_ = s.rdb().ZRem(ctx, QuotaReservedPendingKey, eventID).Err()
		s.expireEventHash(ctx, eventID)
		// If the reserved XADD failed, only the intent message is in PEL. The
		// hash keeps its intent stream ID so the resolver can clear that PEL
		// entry after the ledger commit.
		if intentID := values["intent_stream_id"]; intentID != "" {
			if err := s.Ack(ctx, []string{intentID}); err != nil {
				common.SysError(fmt.Sprintf("quota outbox ack intent %s failed: %s", intentID, err.Error()))
			}
		}
	case "canceled":
		if values["deducted"] == "0" {
			_ = s.rdb().ZRem(ctx, QuotaReservedPendingKey, eventID).Err()
			s.expireEventHash(ctx, eventID)
			return
		}
		s.moveToManual(ctx, eventID)
	case "deducting":
		s.moveToManual(ctx, eventID)
	default:
		s.moveToManual(ctx, eventID)
	}
}

func (s *QuotaService) moveToManual(ctx context.Context, eventID string) {
	if err := s.rdb().ZRem(ctx, QuotaReservedPendingKey, eventID).Err(); err != nil {
		common.SysError(fmt.Sprintf("quota outbox remove reserved index %s failed: %s", eventID, err.Error()))
	}
	if err := s.rdb().ZAdd(ctx, QuotaManualPendingKey, &redis.Z{
		Score:  float64(common.GetTimestamp()),
		Member: eventID,
	}).Err(); err != nil {
		common.SysError(fmt.Sprintf("quota outbox add manual index %s failed: %s", eventID, err.Error()))
	}
}

func (s *QuotaService) resolvePendingMessages(ctx context.Context, olderThan time.Duration) error {
	pending, err := s.rdb().XPendingExt(ctx, &redis.XPendingExtArgs{
		Stream: s.stream(),
		Group:  s.group(),
		Idle:   olderThan,
		Start:  "-",
		End:    "+",
		Count:  100,
	}).Result()
	if err != nil {
		if strings.Contains(err.Error(), "NOGROUP") {
			return nil
		}
		return fmt.Errorf("read quota pending messages: %w", err)
	}

	for _, p := range pending {
		messages, err := s.rdb().XRangeN(ctx, s.stream(), p.ID, p.ID, 1).Result()
		if err != nil {
			common.SysError(fmt.Sprintf("quota outbox read pending %s failed: %s", p.ID, err.Error()))
			continue
		}
		if len(messages) == 0 {
			// The message was trimmed; the PEL entry is stale.
			_ = s.Ack(ctx, []string{p.ID})
			continue
		}
		ev, state, err := quotaEventFromValues(messages[0].Values)
		if err != nil {
			common.SysError(fmt.Sprintf("quota outbox invalid pending %s: %s", p.ID, err.Error()))
			continue
		}

		if ledgerApplied(ctx, s.db(), ev.EventID) {
			_ = s.Ack(ctx, []string{p.ID})
			continue
		}

		if state != "reserved" {
			// Intent and canceled messages are resolved through their hash.
			hashValues, hashErr := s.rdb().HGetAll(ctx, quotaEventKey(ev.EventID)).Result()
			if hashErr != nil || len(hashValues) == 0 {
				continue
			}
			hashState := hashValues["state"]
			if hashState == "canceled" && hashValues["deducted"] == "0" {
				_ = s.Ack(ctx, []string{p.ID})
				continue
			}
			if hashState == "reserved" && hashValues["deducted"] == "1" {
				if err := s.ApplyEvents(ctx, ev.UserID, []QuotaEvent{ev}); err == nil {
					_ = s.Ack(ctx, []string{p.ID})
				}
				continue
			}
			if hashState == "deducting" {
				s.moveToManual(ctx, ev.EventID)
			}
			continue
		}

		if err := s.ApplyEvents(ctx, ev.UserID, []QuotaEvent{ev}); err != nil {
			common.SysError(fmt.Sprintf("quota outbox resolve pending %s failed: %s", p.ID, err.Error()))
			continue
		}
		_ = s.rdb().ZRem(ctx, QuotaReservedPendingKey, ev.EventID).Err()
		_ = s.Ack(ctx, []string{p.ID})
		s.expireEventHash(ctx, ev.EventID)
	}
	return nil
}

func ledgerApplied(ctx context.Context, db *gorm.DB, eventID string) bool {
	if db == nil || eventID == "" {
		return false
	}
	var row QuotaEventLedger
	err := db.WithContext(ctx).Where("event_id = ?", eventID).First(&row).Error
	return err == nil && row.State == 1
}

func normalizeQuotaEvents(userID int64, events []QuotaEvent) ([]QuotaEvent, []string, error) {
	seen := make(map[string]QuotaEvent, len(events))
	for _, ev := range events {
		if strings.TrimSpace(ev.EventID) == "" {
			return nil, nil, errors.New("quota event id is empty")
		}
		if ev.UserID != userID {
			return nil, nil, fmt.Errorf("quota event %s belongs to user %d, not %d", ev.EventID, ev.UserID, userID)
		}
		if prev, ok := seen[ev.EventID]; ok {
			if prev != ev {
				return nil, nil, fmt.Errorf("quota event %s has conflicting payloads", ev.EventID)
			}
			continue
		}
		seen[ev.EventID] = ev
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	// A batch is inserted and selected by event_id. Keep one global order so
	// overlapping batches from concurrent consumers acquire the same unique
	// keys in the same order, instead of relying on Go's random map iteration.
	sort.Strings(ids)
	normalized := make([]QuotaEvent, 0, len(ids))
	for _, id := range ids {
		normalized = append(normalized, seen[id])
	}
	return normalized, ids, nil
}

func stringValuesToAny(values map[string]string) map[string]interface{} {
	out := make(map[string]interface{}, len(values))
	for k, v := range values {
		out[k] = v
	}
	return out
}

func quotaEventFromValues(values map[string]interface{}) (QuotaEvent, string, error) {
	get := func(key string) string {
		v, ok := values[key]
		if !ok || v == nil {
			return ""
		}
		return fmt.Sprint(v)
	}
	ev := QuotaEvent{
		EventID:    get("event_id"),
		InstanceID: get("instance_id"),
	}
	if ev.EventID == "" {
		return ev, "", errors.New("missing event_id")
	}
	userID, err := strconv.ParseInt(get("user_id"), 10, 64)
	if err != nil {
		return ev, "", fmt.Errorf("invalid user_id: %w", err)
	}
	ev.UserID = userID
	if ev.DeltaQuota, err = strconv.ParseInt(get("delta_quota"), 10, 64); err != nil {
		return ev, "", fmt.Errorf("invalid delta_quota: %w", err)
	}
	if ev.DeltaUsedQuota, err = strconv.ParseInt(get("delta_used_quota"), 10, 64); err != nil {
		return ev, "", fmt.Errorf("invalid delta_used_quota: %w", err)
	}
	if ev.DeltaRequestCount, err = strconv.ParseInt(get("delta_request_count"), 10, 64); err != nil {
		return ev, "", fmt.Errorf("invalid delta_request_count: %w", err)
	}
	if ev.CreatedAt, err = strconv.ParseInt(get("created_at"), 10, 64); err != nil {
		return ev, "", fmt.Errorf("invalid created_at: %w", err)
	}
	return ev, get("state"), nil
}

func (s *QuotaService) expireEventHash(ctx context.Context, eventID string) {
	if eventID == "" || s.rdb() == nil {
		return
	}
	if err := s.rdb().Expire(ctx, quotaEventKey(eventID), quotaEventHashTTL).Err(); err != nil {
		common.SysLog(fmt.Sprintf("quota outbox expire event hash %s failed: %s", eventID, err.Error()))
	}
}

var quotaOutboxStartOnce sync.Once

// InitQuotaOutbox starts the consumer and resolver loops. It is a no-op unless
// Redis is enabled and QUOTA_OUTBOX_ENABLED=true, so deploying this code does
// not change production behavior by itself.
func InitQuotaOutbox() {
	if !common.RedisEnabled || !common.QuotaOutboxEnabled {
		return
	}
	quotaOutboxStartOnce.Do(func() {
		svc := NewQuotaService(DB, common.RDB)
		go func() {
			for {
				if err := svc.RunConsumer(context.Background()); err != nil {
					common.SysError(fmt.Sprintf("quota outbox consumer stopped: %s", err.Error()))
					time.Sleep(time.Second)
					continue
				}
				time.Sleep(time.Second)
			}
		}()
		go func() {
			for {
				if err := svc.ResolvePending(context.Background(), 30*time.Second); err != nil {
					common.SysError(fmt.Sprintf("quota outbox resolver failed: %s", err.Error()))
				}
				time.Sleep(2 * time.Second)
			}
		}()
	})
}

// quotaOutboxReserveScript is the hot-path Lua. It wraps redis.pcall around
// each write so a failed XADD/HSET cannot leave the caller uncertain without a
// trace. KEYS: user cache hash, stream, event hash, reserved ZSET, manual ZSET.
// ARGV: event_id, user_id, delta_quota, delta_used_quota,
// delta_request_count, instance_id, created_at, cache_schema.
const quotaOutboxReserveScript = `
local userKey = KEYS[1]
local streamKey = KEYS[2]
local eventKey = KEYS[3]
local reservedKey = KEYS[4]
local manualKey = KEYS[5]

local eventID = ARGV[1]
local userID = ARGV[2]
local deltaQuota = tonumber(ARGV[3])
local deltaUsed = ARGV[4]
local deltaRequest = ARGV[5]
local instanceID = ARGV[6]
local createdAt = ARGV[7]
local schema = ARGV[8]

-- redis.pcall returns an error table instead of aborting the script. Wrap it
-- so every write reports the same (ok, result) shape as the old pcall form.
local function redisTry(cmd, ...)
  local res = redis.pcall(cmd, ...)
  if type(res) == 'table' and res.err then
    return false, res.err
  end
  return true, res
end

if tonumber(redis.call('HGET', userKey, 'Id') or '0') ~= tonumber(userID)
  or tonumber(redis.call('HGET', userKey, 'CacheSchema') or '0') ~= tonumber(schema)
  or redis.call('HEXISTS', userKey, 'Quota') == 0 then
  return -1
end

local balance = tonumber(redis.call('HGET', userKey, 'Quota') or '0')
if deltaQuota < 0 and balance < -deltaQuota then
  return 0
end

redis.call('HSET', eventKey,
  'event_id', eventID,
  'user_id', userID,
  'delta_quota', ARGV[3],
  'delta_used_quota', deltaUsed,
  'delta_request_count', deltaRequest,
  'instance_id', instanceID,
  'created_at', createdAt,
  'state', 'deducting',
  'deducted', '0',
  'balance_before', balance)

local okIntent, intentID = redisTry('XADD', streamKey, '*',
  'event_id', eventID,
  'state', 'intent',
  'user_id', userID,
  'delta_quota', ARGV[3],
  'delta_used_quota', deltaUsed,
  'delta_request_count', deltaRequest,
  'instance_id', instanceID,
  'created_at', createdAt)
if not okIntent then
  redis.call('HSET', eventKey, 'state', 'canceled', 'deducted', '0')
  return -2
end
redis.call('HSET', eventKey, 'intent_stream_id', intentID)

local okDeduct, deductErr = redisTry('HINCRBY', userKey, 'Quota', deltaQuota)
if not okDeduct then
  redis.call('HSET', eventKey, 'state', 'canceled', 'deducted', '0')
  redis.call('XADD', streamKey, '*',
    'event_id', eventID,
    'state', 'canceled',
    'user_id', userID,
    'delta_quota', ARGV[3],
    'delta_used_quota', deltaUsed,
    'delta_request_count', deltaRequest,
    'instance_id', instanceID,
    'created_at', createdAt)
  return -3
end

local okMark = redisTry('HSET', eventKey, 'state', 'reserved', 'deducted', '1')
if not okMark then
  local okComp = redisTry('HINCRBY', userKey, 'Quota', -deltaQuota)
  if okComp then
    redis.call('HSET', eventKey, 'state', 'canceled', 'deducted', '0')
    redis.call('XADD', streamKey, '*',
      'event_id', eventID,
      'state', 'canceled',
      'user_id', userID,
      'delta_quota', ARGV[3],
      'delta_used_quota', deltaUsed,
      'delta_request_count', deltaRequest,
      'instance_id', instanceID,
      'created_at', createdAt)
    return -4
  end
  redis.call('HSET', eventKey, 'state', 'deducting', 'deducted', '0')
  redis.call('XADD', streamKey, '*',
    'event_id', eventID,
    'state', 'uncertain',
    'user_id', userID,
    'delta_quota', ARGV[3],
    'delta_used_quota', deltaUsed,
    'delta_request_count', deltaRequest,
    'instance_id', instanceID,
    'created_at', createdAt)
  redis.call('ZADD', manualKey, createdAt, eventID)
  return -5
end

local okReserved, reservedID = redisTry('XADD', streamKey, '*',
  'event_id', eventID,
  'state', 'reserved',
  'user_id', userID,
  'delta_quota', ARGV[3],
  'delta_used_quota', deltaUsed,
  'delta_request_count', deltaRequest,
  'instance_id', instanceID,
  'created_at', createdAt)
if not okReserved then
  redis.call('HSET', eventKey, 'state', 'reserved', 'deducted', '1')
  redis.call('ZADD', reservedKey, createdAt, eventID)
  return -6
end
redis.call('HSET', eventKey, 'reserved_stream_id', reservedID)

local okIndex = redisTry('ZADD', reservedKey, createdAt, eventID)
if not okIndex then
  return -7
end
return 1
`
