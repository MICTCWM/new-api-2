package controller

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/openai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClientCanceledAfterCommandGoPoolEmpty(t *testing.T) {
	empty := types.NewErrorWithStatusCode(errors.New(constant.CommandGoPoolEmptyMessage), types.ErrorCodeGetChannelFailed, http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
	canceled := types.NewErrorWithStatusCode(context.Canceled, types.ErrorCodeClientCanceled, 499, types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog())
	last := maskOpencodeExhaustedError(empty)

	assert.Same(t, canceled, resolveCommandGoPoolError(canceled, empty, false))
	assert.Same(t, empty, resolveCommandGoPoolError(last, empty, false))
	assert.Same(t, last, resolveCommandGoPoolError(last, empty, true))
	assert.Nil(t, resolveCommandGoPoolError(nil, empty, false))
}

func TestClientCanceledChannelCapacity(t *testing.T) {
	const otherTokens, thisAttempt = 300, 100
	for _, tc := range []struct {
		name          string
		beforeSend    bool
		customAdapter bool
		wantRequests  int32
		wantReserved  int64
	}{
		{name: "before dispatch", beforeSend: true},
		{name: "waiting for headers", wantRequests: 1, wantReserved: thisAttempt},
		{name: "unmarked adapter cancellation", customAdapter: true, wantReserved: thisAttempt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupCommandGoControllerTestDB(t)
			db, err := model.DB.DB()
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, db.Close()) })
			require.NoError(t, model.DB.AutoMigrate(&model.ChannelRPMUsage{}))
			ch := &model.Channel{Id: 7601, Type: constant.ChannelTypeOpenAI}
			ch.SetOtherSettings(dto.ChannelOtherSettings{ChannelConcurrencyLimit: 2, ChannelTPMLimit: 1000})
			require.NoError(t, model.DB.Create(ch).Error)
			// Keep a second reservation live so duplicate releases are observable.
			for _, tokens := range []int64{otherTokens, thisAttempt} {
				ok, reason, err := model.ReserveChannelCapacity(ch, common.GetTimestamp(), tokens)
				require.NoError(t, err)
				require.True(t, ok, reason)
			}

			c := newSharedPoolControllerContext(t)
			downstream, disconnect := context.WithCancel(c.Request.Context())
			defer disconnect()
			c.Request = c.Request.WithContext(downstream)
			guard, stop := context.WithTimeout(context.Background(), 5*time.Second)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				disconnect()
				select {
				case <-r.Context().Done():
				case <-guard.Done():
				}
			}))
			defer server.Close()
			defer stop()
			info := &relaycommon.RelayInfo{
				IsStream: true, DisablePing: true, UpstreamContext: guard,
				ChannelMeta:              &relaycommon.ChannelMeta{ChannelType: ch.Type, ChannelBaseUrl: server.URL},
				ChannelTPMReservedTokens: thisAttempt,
			}
			var apiErr *types.NewAPIError
			if tc.customAdapter {
				disconnect()
				apiErr = types.NewErrorWithStatusCode(context.Canceled, types.ErrorCodeClientCanceled, 499)
			} else {
				if tc.beforeSend {
					disconnect()
				}
				_, err := (&openai.Adaptor{}).DoRequest(c, info, strings.NewReader("{}"))
				require.ErrorIs(t, err, context.Canceled)
				apiErr = types.NewOpenAIError(err, types.ErrorCodeDoRequestFailed, http.StatusInternalServerError)
			}
			require.True(t, types.IsClientCanceledError(apiErr))
			require.NoError(t, guard.Err())
			assert.Equal(t, tc.wantRequests, requests.Load())
			wake := service.CurrentChannelQueueWake()
			finishChannelAttemptCapacity(c, ch, info, true, apiErr)
			assert.Equal(t, tc.wantReserved, info.ChannelTPMReservedTokens)
			usage, err := model.GetChannelConcurrencyUsageSnapshot(ch.Id, common.GetTimestamp())
			require.NoError(t, err)
			assert.Equal(t, otherTokens+tc.wantReserved, usage.TPMCount)
			assert.Equal(t, 1, usage.ConcurrencyCount)
			select {
			case <-wake:
			default:
				assert.Fail(t, "channel capacity waiters were not notified")
			}
		})
	}
}
