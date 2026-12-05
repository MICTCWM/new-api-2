// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordedQuotaFetch struct {
	origin string
	apiKey string
}

type quotaHandlerStubs struct {
	fetches  []recordedQuotaFetch
	calibers []*model.Channel
}

// stubQuotaUpstream replaces the handler's upstream and calibration seams so no
// test ever reaches commandcode.ai.
func stubQuotaUpstream(t *testing.T) *quotaHandlerStubs {
	t.Helper()
	stubs := &quotaHandlerStubs{}
	previousFetch := commandcodeQuotaFetcher
	previousCalibrator := commandChannelCalibrator
	commandcodeQuotaFetcher = func(_ context.Context, _ *http.Client, origin, apiKey string) (*service.CommandcodeQuotaReport, error) {
		stubs.fetches = append(stubs.fetches, recordedQuotaFetch{origin: origin, apiKey: apiKey})
		return &service.CommandcodeQuotaReport{}, nil
	}
	commandChannelCalibrator = func(_ context.Context, channel *model.Channel, _ *http.Client, _ time.Time, _ bool) (bool, error) {
		stubs.calibers = append(stubs.calibers, channel)
		return false, nil
	}
	t.Cleanup(func() {
		commandcodeQuotaFetcher = previousFetch
		commandChannelCalibrator = previousCalibrator
	})
	return stubs
}

func newQuotaHandlerContext(t *testing.T, channelID string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/channel/"+channelID+"/commandcode/quota", nil)
	c.Params = gin.Params{{Key: "id", Value: channelID}}
	return c, recorder
}

// A pool-served Command (62) channel may leave its key empty: the quota lookup
// borrows a usable pool account key read-only, and the channel-level calibration
// is skipped because a pooled channel has no channel-level window.
func TestGetCommandcodeChannelQuotaUsesPoolAccountForEmptyKey(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	stubs := stubQuotaUpstream(t)

	baseURL := "https://api.commandcode.ai/provider/v1"
	channel := &model.Channel{
		Id:      7611,
		Type:    constant.ChannelTypeCommand,
		Key:     "",
		Name:    "command-pool-quota",
		BaseURL: &baseURL,
		Status:  common.ChannelStatusEnabled,
	}
	require.NoError(t, model.DB.Create(channel).Error)
	account := &model.CommandGoAccount{
		ChannelId: channel.Id,
		Name:      "pooled",
		ApiKey:    "user_quota_pool01",
		Status:    model.CommandGoAccountStatusActive,
	}
	require.NoError(t, model.DB.Create(account).Error)

	c, recorder := newQuotaHandlerContext(t, "7611")
	GetCommandcodeChannelQuota(c)

	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"success":true`)
	require.Len(t, stubs.fetches, 1)
	assert.Equal(t, "user_quota_pool01", stubs.fetches[0].apiKey)
	assert.Equal(t, service.CommandcodeDefaultOrigin, stubs.fetches[0].origin)
	assert.Empty(t, stubs.calibers, "pooled channels must not run channel-level calibration")

	// Selection is read-only: neither the round-robin cursor nor health counters move.
	stored, err := model.GetCommandGoAccount(channel.Id, account.Id)
	require.NoError(t, err)
	assert.Zero(t, stored.LastUsedAt)
	assert.Zero(t, stored.ConsecutiveFailures)
}

// An empty pool must report a pool error, not a missing-api-key error.
func TestGetCommandcodeChannelQuotaReportsEmptyPool(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	stubs := stubQuotaUpstream(t)

	baseURL := "https://api.commandcode.ai/provider/v1"
	channel := &model.Channel{
		Id:      7612,
		Type:    constant.ChannelTypeCommand,
		Key:     "",
		Name:    "command-pool-empty",
		BaseURL: &baseURL,
		Status:  common.ChannelStatusEnabled,
	}
	require.NoError(t, model.DB.Create(channel).Error)
	// A channel marked as pooled by an existing but unusable account.
	require.NoError(t, model.DB.Create(&model.CommandGoAccount{
		ChannelId: channel.Id, Name: "error", ApiKey: "user_quota_error01",
		Status: model.CommandGoAccountStatusError,
	}).Error)

	c, recorder := newQuotaHandlerContext(t, "7612")
	GetCommandcodeChannelQuota(c)

	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"success":false`)
	assert.Contains(t, recorder.Body.String(), commandPoolQuotaEmptyMessage)
	assert.NotContains(t, recorder.Body.String(), "api key is required")
	assert.Empty(t, stubs.fetches)
}

// A non-pooled Command (62) channel keeps its current behavior: the channel key
// is used and the channel-level calibration still runs.
func TestGetCommandcodeChannelQuotaKeepsSingleKeyPath(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	stubs := stubQuotaUpstream(t)

	baseURL := "https://api.commandcode.ai/provider/v1"
	channel := &model.Channel{
		Id:      7613,
		Type:    constant.ChannelTypeCommand,
		Key:     "channel-key",
		Name:    "command-single",
		BaseURL: &baseURL,
		Status:  common.ChannelStatusEnabled,
	}
	require.NoError(t, model.DB.Create(channel).Error)

	c, recorder := newQuotaHandlerContext(t, "7613")
	GetCommandcodeChannelQuota(c)

	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"success":true`)
	require.Len(t, stubs.fetches, 1)
	assert.Equal(t, "channel-key", stubs.fetches[0].apiKey)
	require.Len(t, stubs.calibers, 1)
	assert.Equal(t, channel.Id, stubs.calibers[0].Id)
}

// Without pool accounts an empty key is still an error: the pool fallback must
// not hide a genuinely unconfigured channel.
func TestGetCommandcodeChannelQuotaRejectsEmptyKeyWithoutPool(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	stubs := stubQuotaUpstream(t)

	baseURL := "https://api.commandcode.ai/provider/v1"
	channel := &model.Channel{
		Id:      7614,
		Type:    constant.ChannelTypeCommand,
		Key:     "",
		Name:    "command-empty",
		BaseURL: &baseURL,
		Status:  common.ChannelStatusEnabled,
	}
	require.NoError(t, model.DB.Create(channel).Error)

	c, recorder := newQuotaHandlerContext(t, "7614")
	GetCommandcodeChannelQuota(c)

	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "api key is required")
	assert.Empty(t, stubs.fetches)
}
