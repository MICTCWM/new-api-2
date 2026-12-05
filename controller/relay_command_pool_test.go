// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package controller

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/command"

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

	attempt, err := resolveCommandPoolAttempt(channel)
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

		attempt, err := resolveCommandPoolAttempt(channel)
		require.NoError(t, err)
		assert.Nil(t, attempt.account)
		assert.False(t, attempt.poolEmpty)
	})

	t.Run("every account unusable", func(t *testing.T) {
		channel := createSharedPoolControllerChannel(t, 7403, constant.ChannelTypeCommand, command.Model)
		createSharedPoolControllerAccount(t, 7403, "user_sharedpool02", model.CommandGoAccountStatusNoQuota)

		attempt, err := resolveCommandPoolAttempt(channel)
		require.NoError(t, err)
		assert.Nil(t, attempt.account)
		assert.False(t, attempt.poolEmpty, "a 62 channel with its own key falls back to it instead of being skipped")
	})

	t.Run("non-command channel is untouched", func(t *testing.T) {
		channel := createSharedPoolControllerChannel(t, 7404, constant.ChannelTypeOpenAI, "gpt-4o")
		createSharedPoolControllerAccount(t, 7404, "user_sharedpool03", model.CommandGoAccountStatusActive)

		attempt, err := resolveCommandPoolAttempt(channel)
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

	attempt, err := resolveCommandPoolAttempt(channel)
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

	attempt, err := resolveCommandPoolAttempt(channel)
	require.NoError(t, err)
	assert.Nil(t, attempt.account)
	assert.True(t, attempt.poolEmpty)
}

func TestResolveCommandPoolAttemptWithNilChannel(t *testing.T) {
	attempt, err := resolveCommandPoolAttempt(nil)
	require.NoError(t, err)
	assert.Nil(t, attempt.account)
	assert.False(t, attempt.poolEmpty)
}
