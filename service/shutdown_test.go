package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newShutdownTestServer(t *testing.T, handler http.HandlerFunc) *HTTPServer {
	t.Helper()
	setupBillingRefunds(t)
	export := common.DataExportEnabled
	common.DataExportEnabled = false
	t.Cleanup(func() { common.DataExportEnabled = export })
	s := NewHTTPServer("", handler)
	noop := func() error { return nil }
	s.closeQuota, s.closeLogs, s.closeDB = noop, noop, noop
	return s
}

func TestShutdownForcedCloseJoinsHandlerRefundBeforeQuotaDrain(t *testing.T) {
	entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	session := &BillingSession{
		relayInfo: &relaycommon.RelayInfo{UserId: 1, IsPlayground: true},
		funding:   &WalletFunding{userId: 1, consumed: 10}, tokenConsumed: 10,
	}
	srv := newShutdownTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		c, _ := gin.CreateTestContext(w)
		c.Request = r
		defer session.Refund(c)
		close(entered)
		<-r.Context().Done()
		close(cancelled)
		<-release
	})
	seedUser(t, 1, 90)
	var atDrain model.User
	srv.closeQuota = func() error { return model.DB.First(&atDrain, 1).Error }
	server := httptest.NewUnstartedServer(nil)
	server.Config = srv.Server
	server.Start()
	defer server.Close()
	defer close(release)
	client := make(chan error, 1)
	go func() {
		resp, err := server.Client().Get(server.URL)
		if resp != nil {
			resp.Body.Close()
		}
		client <- err
	}()
	select {
	case <-entered:
	case err := <-client:
		require.Failf(t, "request did not enter handler", "client error: %v", err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- srv.ShutdownAndDrain(0) }()
	<-cancelled
	require.Error(t, <-client, "Close should interrupt the pending response")
	assert.Empty(t, stopped)
	release <- struct{}{}
	require.NoError(t, <-stopped)
	assert.Equal(t, 100, atDrain.Quota)
	assert.False(t, session.NeedsRefund())
}

func startDetachedRefundHandler(t *testing.T, funding FundingSource, release <-chan struct{}) (*HTTPServer, *BillingSession) {
	t.Helper()
	session := &BillingSession{
		relayInfo: &relaycommon.RelayInfo{UserId: 1, IsPlayground: true},
		funding:   funding, tokenConsumed: 10,
	}
	// Like a hijacked request, this handler outlives a successful http.Shutdown.
	srv := newShutdownTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		c, _ := gin.CreateTestContext(w)
		c.Request = r
		defer session.Refund(c)
		<-r.Context().Done()
		<-release
	})
	seedUser(t, 1, 90)
	req := httptest.NewRequestWithContext(srv.BaseContext(nil), http.MethodGet, "/", nil)
	go srv.Handler.ServeHTTP(httptest.NewRecorder(), req)
	synctest.Wait()
	return srv, session
}

func TestShutdownJoinsLateHandlerRefundBeforeQuotaDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		wallet := &blockedWalletRefund{
			WalletFunding: WalletFunding{userId: 1, consumed: 10},
			entered:       make(chan struct{}), release: make(chan struct{}),
		}
		srv, session := startDetachedRefundHandler(t, wallet, release)
		var atDrain model.User
		srv.closeQuota = func() error { return model.DB.First(&atDrain, 1).Error }
		stopped := make(chan error, 1)
		go func() { stopped <- srv.ShutdownAndDrain(0) }()
		<-srv.BaseContext(nil).Done()
		time.Sleep(11 * time.Second)
		synctest.Wait()
		assert.Empty(t, stopped)
		close(release)
		synctest.Wait()
		assert.False(t, session.NeedsRefund(), "the handler's deferred refund must be accepted")
		assert.Zero(t, atDrain.Quota, "quota drain must wait for the blocked refund")
		close(wallet.release)
		require.NoError(t, <-stopped)
		assert.Equal(t, 100, atDrain.Quota)
	})
}

func TestShutdownDeadlineLeavesWritersOpenForDetachedHandler(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		srv, session := startDetachedRefundHandler(t, &WalletFunding{userId: 1, consumed: 10}, release)
		var calls []string
		srv.closeQuota = func() error { calls = append(calls, "quota"); return nil }
		srv.closeLogs = func() error { calls = append(calls, "logs"); return nil }
		srv.closeDB = func() error { calls = append(calls, "database"); return nil }
		const httpGrace = 5 * time.Second
		start := time.Now()
		stopped := make(chan error, 1)
		go func() { stopped <- srv.ShutdownAndDrain(httpGrace) }()
		<-srv.BaseContext(nil).Done()
		late := httptest.NewRecorder()
		srv.Handler.ServeHTTP(late, httptest.NewRequest(http.MethodGet, "/late", nil))
		assert.Equal(t, http.StatusServiceUnavailable, late.Code)
		err := <-stopped
		assert.Equal(t, httpGrace+time.Minute, time.Since(start))
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.ErrorContains(t, err, "HTTP handlers")
		close(release)
		synctest.Wait()
		assert.Empty(t, calls)
		assert.False(t, session.NeedsRefund())
		assert.Equal(t, 100, getUserQuota(t, 1))
	})
}

func TestShutdownDeadlineDoesNotCloseUnderWriters(t *testing.T) {
	for _, tc := range []struct {
		blocked string
		want    []string
	}{
		{"refund", nil},
		{"quota", []string{"quota"}},
		{"logs", []string{"quota", "logs"}},
		{"database", []string{"quota", "logs", "database"}},
	} {
		t.Run(tc.blocked, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := newShutdownTestServer(t, nil)
				release := make(chan struct{})
				if tc.blocked == "refund" {
					wallet := &blockedWalletRefund{entered: make(chan struct{}), release: release}
					session := &BillingSession{relayInfo: &relaycommon.RelayInfo{IsPlayground: true}, funding: wallet, tokenConsumed: 1}
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					session.Refund(c)
					<-wallet.entered
				}
				var calls []string
				step := func(name string) error {
					calls = append(calls, name)
					if tc.blocked == name {
						if name == "logs" {
							return context.DeadlineExceeded // CloseLogBatch timed out with an active writer.
						}
						<-release // Driver ignores cancellation.
					}
					return nil
				}
				srv.closeQuota = func() error { return step("quota") }
				srv.closeLogs = func() error { return step("logs") }
				srv.closeDB = func() error { return step("database") }
				err := srv.ShutdownAndDrain(0)
				close(release)
				synctest.Wait()
				require.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Equal(t, tc.want, calls)
			})
		})
	}
}
