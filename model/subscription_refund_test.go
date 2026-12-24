package model

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestRefundSubscriptionPreConsumeSingleConnectionRollbackAndRetry(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), newGormConfig(true))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	defer pool.Close()
	require.NoError(t, db.AutoMigrate(&UserSubscription{}, &SubscriptionPreConsumeRecord{}))
	// A nested transaction would wait forever for the single connection.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	oldDB := DB
	DB = db.WithContext(ctx)
	defer func() { DB = oldDB }()

	sub := UserSubscription{UserId: 1, AmountTotal: 100, AmountUsed: 50}
	require.NoError(t, DB.Create(&sub).Error)
	record := SubscriptionPreConsumeRecord{RequestId: "refund-once", UserId: 1, UserSubscriptionId: sub.Id, PreConsumed: 20, Status: "consumed"}
	require.NoError(t, DB.Create(&record).Error)
	failure := errors.New("failed to mark subscription refunded")
	failOnce := true
	require.NoError(t, DB.Callback().Update().After("gorm:update").Register("test:refund_marker", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*SubscriptionPreConsumeRecord); ok && failOnce {
			failOnce = false
			tx.AddError(failure)
		}
	}))

	require.ErrorIs(t, RefundSubscriptionPreConsume(record.RequestId), failure)
	require.NoError(t, DB.First(&sub, sub.Id).Error)
	require.NoError(t, DB.First(&record, record.Id).Error)
	assert.EqualValues(t, 50, sub.AmountUsed)
	assert.Equal(t, "consumed", record.Status)

	require.NoError(t, RefundSubscriptionPreConsume(record.RequestId))
	require.NoError(t, RefundSubscriptionPreConsume(record.RequestId))
	require.NoError(t, DB.First(&sub, sub.Id).Error)
	require.NoError(t, DB.First(&record, record.Id).Error)
	assert.EqualValues(t, 30, sub.AmountUsed)
	assert.Equal(t, "refunded", record.Status)
}
