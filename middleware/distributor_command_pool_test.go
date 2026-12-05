// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func useSharedPoolMiddlewareDB(t *testing.T) {
	t.Helper()
	previousDB := model.DB
	previousType := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.CommandGoAccount{}))
	model.DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		model.DB = previousDB
		common.SetMainDatabaseType(previousType)
	})
}

func createSharedPoolMiddlewareChannel(t *testing.T, id int, channelType int) *model.Channel {
	t.Helper()
	channel := &model.Channel{
		Id:     id,
		Type:   channelType,
		Key:    "channel-key",
		Name:   "shared-pool-middleware",
		Models: "deepseek/deepseek-v4-flash",
		Status: common.ChannelStatusEnabled,
	}
	require.NoError(t, model.DB.Create(channel).Error)
	return channel
}

func createSharedPoolMiddlewareAccount(t *testing.T, channelID int, apiKey string) {
	t.Helper()
	require.NoError(t, model.DB.Create(&model.CommandGoAccount{
		ChannelId: channelID,
		Name:      apiKey,
		ApiKey:    apiKey,
		Status:    model.CommandGoAccountStatusActive,
	}).Error)
}

func statusCodeMappingFor(t *testing.T, channel *model.Channel) map[string]any {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	require.Nil(t, SetupContextForSelectedChannel(c, channel, "deepseek/deepseek-v4-flash"))

	raw := common.GetContextKeyString(c, constant.ContextKeyChannelStatusCodeMapping)
	mapping := make(map[string]any)
	if raw != "" {
		require.NoError(t, common.Unmarshal([]byte(raw), &mapping))
	}
	return mapping
}

// A pooled Command (62) channel maps upstream 402 to 429 exactly like Command Go
// (63), so the HTTP layer matches the in-stream quota signal.
func TestSetupContextMaps402To429ForPooledCommandChannel(t *testing.T) {
	useSharedPoolMiddlewareDB(t)

	pooled := createSharedPoolMiddlewareChannel(t, 7501, constant.ChannelTypeCommand)
	createSharedPoolMiddlewareAccount(t, 7501, "user_mwpool01")
	assert.EqualValues(t, http.StatusTooManyRequests, statusCodeMappingFor(t, pooled)["402"])

	commandGo := createSharedPoolMiddlewareChannel(t, 7502, constant.ChannelTypeCommandGo)
	createSharedPoolMiddlewareAccount(t, 7502, "user_mwpool02")
	assert.EqualValues(t, http.StatusTooManyRequests, statusCodeMappingFor(t, commandGo)["402"])

	// A plain single-key Command (62) channel keeps its own mapping: it never
	// uses pool-account attribution, so 402 must not be rewritten.
	single := createSharedPoolMiddlewareChannel(t, 7503, constant.ChannelTypeCommand)
	mapping := statusCodeMappingFor(t, single)
	_, mapped := mapping["402"]
	assert.False(t, mapped, "a non-pooled 62 channel must keep its status code mapping unchanged")
}
