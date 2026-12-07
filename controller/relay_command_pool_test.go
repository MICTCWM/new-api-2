// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/command"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relaydto "github.com/QuantumNous/new-api/relaykit/dto"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createSharedPoolControllerChannel(t *testing.T, id int, channelType int, models string) *model.Channel {
	t.Helper()
	channel := &model.Channel{
		Id:     id,
		Type:   channelType,
		Key:    "channel-key",
		Name:   "shared-pool-test",
		Models: models,
		Status: common.ChannelStatusEnabled,
	}
	require.NoError(t, model.DB.Create(channel).Error)
	return channel
}

func createSharedPoolControllerAccount(t *testing.T, channelID int, apiKey string, status string) {
	t.Helper()
	require.NoError(t, model.DB.Create(&model.CommandGoAccount{
		ChannelId: channelID,
		Name:      apiKey,
		ApiKey:    apiKey,
		Status:    status,
	}).Error)
}

// A Command (62) channel with imported accounts must serve requests with the
// pool account key while still hitting provider/v1.
func TestResolveCommandPoolAttemptUsesPoolAccountForCommandChannel(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	channel := createSharedPoolControllerChannel(t, 7401, constant.ChannelTypeCommand, command.Model)
	createSharedPoolControllerAccount(t, 7401, "user_sharedpool01", model.CommandGoAccountStatusActive)

	attempt, err := resolveCommandPoolAttempt(nil, nil, channel)
	require.NoError(t, err)
	require.NotNil(t, attempt.account)
	assert.Equal(t, "user_sharedpool01", attempt.account.key)
	assert.False(t, attempt.poolEmpty)
}

// A Command (62) channel whose pool holds no usable account must fall back to
// its own channel key instead of being skipped like Command Go (63), as long as
// it has a key at all.
func TestResolveCommandPoolAttemptFallsBackToChannelKeyForCommandChannel(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	t.Run("no accounts at all", func(t *testing.T) {
		channel := createSharedPoolControllerChannel(t, 7402, constant.ChannelTypeCommand, command.Model)

		attempt, err := resolveCommandPoolAttempt(nil, nil, channel)
		require.NoError(t, err)
		assert.Nil(t, attempt.account)
		assert.False(t, attempt.poolEmpty)
	})

	t.Run("every account unusable", func(t *testing.T) {
		channel := createSharedPoolControllerChannel(t, 7403, constant.ChannelTypeCommand, command.Model)
		createSharedPoolControllerAccount(t, 7403, "user_sharedpool02", model.CommandGoAccountStatusNoQuota)

		attempt, err := resolveCommandPoolAttempt(nil, nil, channel)
		require.NoError(t, err)
		assert.Nil(t, attempt.account)
		assert.False(t, attempt.poolEmpty, "a 62 channel with its own key falls back to it instead of being skipped")
	})

	t.Run("non-command channel is untouched", func(t *testing.T) {
		channel := createSharedPoolControllerChannel(t, 7404, constant.ChannelTypeOpenAI, "gpt-4o")
		createSharedPoolControllerAccount(t, 7404, "user_sharedpool03", model.CommandGoAccountStatusActive)

		attempt, err := resolveCommandPoolAttempt(nil, nil, channel)
		require.NoError(t, err)
		assert.Nil(t, attempt.account)
		assert.False(t, attempt.poolEmpty)
	})
}

// A pooled Command (62) channel may leave its key empty. With no usable pool
// account there is nothing left to call upstream with, so the attempt must be
// reported as pool-empty and skipped exactly like Command Go (63).
func TestResolveCommandPoolAttemptKeepsPoolEmptyForCommandChannelWithoutKey(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	channel := createSharedPoolControllerChannel(t, 7406, constant.ChannelTypeCommand, command.Model)
	channel.Key = ""
	require.NoError(t, model.DB.Save(channel).Error)
	createSharedPoolControllerAccount(t, 7406, "user_sharedpool05", model.CommandGoAccountStatusNoQuota)

	attempt, err := resolveCommandPoolAttempt(nil, nil, channel)
	require.NoError(t, err)
	assert.Nil(t, attempt.account)
	assert.True(t, attempt.poolEmpty)
}

// Command Go (63) keeps its 503 pool-empty behaviour: an exhausted pool must
// skip the channel, never silently borrow the channel key.
func TestResolveCommandPoolAttemptKeepsPoolEmptyForCommandGo(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	channel := createSharedPoolControllerChannel(t, 7405, constant.ChannelTypeCommandGo, command.V41Model)
	createSharedPoolControllerAccount(t, 7405, "user_sharedpool04", model.CommandGoAccountStatusError)

	attempt, err := resolveCommandPoolAttempt(nil, nil, channel)
	require.NoError(t, err)
	assert.Nil(t, attempt.account)
	assert.True(t, attempt.poolEmpty)
}

func TestResolveCommandPoolAttemptWithNilChannel(t *testing.T) {
	attempt, err := resolveCommandPoolAttempt(nil, nil, nil)
	require.NoError(t, err)
	assert.Nil(t, attempt.account)
	assert.False(t, attempt.poolEmpty)
}

func newSharedPoolControllerContext(t *testing.T) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Request.Header.Set("Content-Type", "application/json")
	return c
}

func sharedPoolAuthorization(t *testing.T, c *gin.Context, channel *model.Channel) string {
	t.Helper()
	header := http.Header{}
	info := &relaycommon.RelayInfo{IsChannelTest: true, ChannelMeta: &relaycommon.ChannelMeta{
		ChannelType: constant.ChannelTypeCommand,
		ApiKey:      channel.Key,
	}}
	require.NoError(t, (&command.Adaptor{}).SetupRequestHeader(c, &header, info))
	return header.Get("Authorization")
}

// The relay retry loop reuses one gin context across attempts. A later attempt
// that runs on a Command (62) channel with no usable pool account must not
// inherit the account key selected for the previous attempt: the adaptor
// prefers the context key, so the stale key would be sent upstream in place of
// the channel's own credential.
func TestRelayAttemptClearsStaleCommandPoolAccountKey(t *testing.T) {
	setupCommandGoControllerTestDB(t)

	pooled := createSharedPoolControllerChannel(t, 7410, constant.ChannelTypeCommand, command.Model)
	createSharedPoolControllerAccount(t, 7410, "user_stale01", model.CommandGoAccountStatusActive)

	fallback := createSharedPoolControllerChannel(t, 7411, constant.ChannelTypeCommand, command.Model)
	fallback.Key = "fallback-channel-key"
	require.NoError(t, model.DB.Save(fallback).Error)

	c := newSharedPoolControllerContext(t)

	pooledAttempt, err := resolveCommandPoolAttempt(nil, nil, pooled)
	require.NoError(t, err)
	require.NotNil(t, pooledAttempt.account)
	require.NotNil(t, applyCommandPoolAttempt(c, pooledAttempt))
	require.Equal(t, "Bearer user_stale01", sharedPoolAuthorization(t, c, pooled))

	fallbackAttempt, err := resolveCommandPoolAttempt(nil, nil, fallback)
	require.NoError(t, err)
	assert.Nil(t, fallbackAttempt.account)
	assert.False(t, fallbackAttempt.pooled, "a 62 channel without imported accounts stays single-key")

	assert.Nil(t, applyCommandPoolAttempt(c, fallbackAttempt))
	assert.Empty(t, common.GetContextKeyString(c, constant.ContextKeyCommandGoAccountKey),
		"an attempt without a pool account must clear the key inherited from the previous attempt")
	assert.Equal(t, "Bearer fallback-channel-key", sharedPoolAuthorization(t, c, fallback))
}

// A pooled Command (62) channel that fell back to its own key must clear the
// key too, even though nothing rewrites it: same reused context, same hazard.
func TestRelayAttemptClearsStaleCommandPoolAccountKeyOnPoolFallback(t *testing.T) {
	setupCommandGoControllerTestDB(t)

	pooled := createSharedPoolControllerChannel(t, 7420, constant.ChannelTypeCommand, command.Model)
	createSharedPoolControllerAccount(t, 7420, "user_stale02", model.CommandGoAccountStatusActive)

	exhausted := createSharedPoolControllerChannel(t, 7421, constant.ChannelTypeCommand, command.Model)
	exhausted.Key = "exhausted-channel-key"
	require.NoError(t, model.DB.Save(exhausted).Error)
	createSharedPoolControllerAccount(t, 7421, "user_stale03", model.CommandGoAccountStatusNoQuota)

	c := newSharedPoolControllerContext(t)

	pooledAttempt, err := resolveCommandPoolAttempt(nil, nil, pooled)
	require.NoError(t, err)
	require.NotNil(t, applyCommandPoolAttempt(c, pooledAttempt))

	fallbackAttempt, err := resolveCommandPoolAttempt(nil, nil, exhausted)
	require.NoError(t, err)
	assert.Nil(t, fallbackAttempt.account)
	assert.True(t, fallbackAttempt.pooled)

	assert.Nil(t, applyCommandPoolAttempt(c, fallbackAttempt))
	assert.Empty(t, common.GetContextKeyString(c, constant.ContextKeyCommandGoAccountKey))
	assert.Equal(t, "Bearer exhausted-channel-key", sharedPoolAuthorization(t, c, exhausted))
}

// 账号级代理必须在每次 attempt 覆盖渠道设置；同渠道重试换到没有专属代理的
// 账号时，要还原渠道自己的出口，不能继承上一个账号的代理。
func TestRelayAttemptAppliesAndResetsCommandPoolAccountProxy(t *testing.T) {
	setupCommandGoControllerTestDB(t)

	channel := createSharedPoolControllerChannel(t, 7430, constant.ChannelTypeCommandGo, command.Model)
	setting := channel.GetSetting()
	setting.Proxy = "socks5://10.0.0.1:1080"
	channel.SetSetting(setting)
	require.NoError(t, model.DB.Save(channel).Error)

	createSharedPoolControllerAccount(t, 7430, "user_proxy01", model.CommandGoAccountStatusActive)
	createSharedPoolControllerAccount(t, 7430, "user_proxy02", model.CommandGoAccountStatusActive)
	require.NoError(t, model.DB.Model(&model.CommandGoAccount{}).
		Where("channel_id = ? AND name = ?", 7430, "user_proxy01").
		Update("proxy", "socks5://10.0.0.2:1080").Error)

	c := newSharedPoolControllerContext(t)
	common.SetContextKey(c, constant.ContextKeyChannelSetting, relaydto.ChannelSettings{Proxy: "socks5://10.0.0.1:1080"})

	first, err := resolveCommandPoolAttempt(nil, nil, channel)
	require.NoError(t, err)
	require.NotNil(t, first.account)
	applyCommandPoolAttempt(c, first)
	ctxSetting, ok := common.GetContextKeyType[relaydto.ChannelSettings](c, constant.ContextKeyChannelSetting)
	require.True(t, ok)
	assert.Equal(t, "socks5://10.0.0.2:1080", ctxSetting.Proxy)

	second, err := resolveCommandPoolAttempt(nil, nil, channel)
	require.NoError(t, err)
	require.NotNil(t, second.account)
	applyCommandPoolAttempt(c, second)
	ctxSetting, ok = common.GetContextKeyType[relaydto.ChannelSettings](c, constant.ContextKeyChannelSetting)
	require.True(t, ok)
	assert.Equal(t, "socks5://10.0.0.1:1080", ctxSetting.Proxy,
		"the next account has no dedicated proxy and must fall back to the channel proxy")
}
