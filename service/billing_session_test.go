package service

import (
	"net/http/httptest"
	"testing"
	"testing/synctest"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type blockedWalletRefund struct {
	WalletFunding
	entered, release chan struct{}
}

func (w *blockedWalletRefund) Refund() error {
	close(w.entered)
	<-w.release
	return w.WalletFunding.Refund()
}

func setupBillingRefunds(t *testing.T) {
	t.Helper()
	truncate(t)
	oldRefunds, oldRedis, oldBatch := billingRefunds, common.RedisEnabled, common.BatchUpdateEnabled
	billingRefunds, common.RedisEnabled, common.BatchUpdateEnabled = &drainGroup{}, false, false
	t.Cleanup(func() {
		WaitBillingRefunds()
		billingRefunds, common.RedisEnabled, common.BatchUpdateEnabled = oldRefunds, oldRedis, oldBatch
	})
}

func TestWaitBillingRefundsJoinsWalletAndTokenAndSealsDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupBillingRefunds(t)
		seedUser(t, 1, 90)
		seedToken(t, 2, 1, "refund-token", 50)
		require.NoError(t, model.DecreaseTokenQuota(2, "refund-token", 10))
		wallet := &blockedWalletRefund{
			WalletFunding: WalletFunding{userId: 1, consumed: 10},
			entered:       make(chan struct{}), release: make(chan struct{}),
		}
		defer close(wallet.release)
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		info := &relaycommon.RelayInfo{UserId: 1, TokenId: 2, TokenKey: "refund-token"}
		session := &BillingSession{relayInfo: info, funding: wallet, tokenConsumed: 10}
		session.Refund(ctx)
		<-wallet.entered
		session.Refund(ctx)
		drained := make(chan struct{}, 2)
		for range 2 {
			go func() {
				WaitBillingRefunds()
				drained <- struct{}{}
			}()
		}
		synctest.Wait()
		assert.Empty(t, drained)
		late := &BillingSession{relayInfo: info, funding: &WalletFunding{userId: 1, consumed: 4}, tokenConsumed: 4}
		late.Refund(ctx)
		assert.True(t, late.NeedsRefund(), "a rejected refund must not be marked as dispatched")
		synctest.Wait()
		assert.Equal(t, 90, getUserQuota(t, 1))
		assert.Equal(t, 40, getTokenRemainQuota(t, 2))
		wallet.release <- struct{}{}
		<-drained
		<-drained
		assert.Equal(t, 100, getUserQuota(t, 1))
		assert.Equal(t, 50, getTokenRemainQuota(t, 2))
		assert.Zero(t, getTokenUsedQuota(t, 2))
	})
}
