// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/command"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupCommandGoControllerTestDB(t *testing.T) {
	t.Helper()
	previousDB := model.DB
	previousType := common.MainDatabaseType()
	previousCache := common.MemoryCacheEnabled
	previousRedis := common.RedisEnabled
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.CommandGoAccount{}, &model.Ability{}, &model.CommandChannelUsage{}, &model.CommandPoolUsage{}))
	model.DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	common.MemoryCacheEnabled = false
	// Audit logging resolves the operator name through the user cache first;
	// without a live Redis client that path dereferences a nil conn.
	common.RedisEnabled = false
	t.Cleanup(func() {
		model.DB = previousDB
		common.SetMainDatabaseType(previousType)
		common.MemoryCacheEnabled = previousCache
		common.RedisEnabled = previousRedis
	})
}

func createCommandGoControllerTestChannel(t *testing.T, id int, channelType int) {
	t.Helper()
	channel := &model.Channel{Id: id, Type: channelType, Key: "channel-key", Name: "cg-test", Status: common.ChannelStatusEnabled}
	require.NoError(t, model.DB.Create(channel).Error)
}

func newCommandGoHandlerContext(t *testing.T, method, path string, body string, params gin.Params) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	ctx.Request = httptest.NewRequest(method, path, reader)
	ctx.Request.Header.Set("Content-Type", "application/json")
	ctx.Params = params
	return ctx, recorder
}

func TestMaskCommandGoKey(t *testing.T) {
	tests := []struct {
		name string
		key  string
		want string
	}{
		{name: "empty", key: "", want: ""},
		{name: "short standard mask", key: "user_abc", want: "us****bc"},
		{name: "boundary standard mask", key: "1234567890", want: "1234**********7890"},
		{name: "user prefix preserved", key: "user_abcdefghijklmnopqrstuvwxyz", want: "user_****wxyz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, maskCommandGoKey(tt.key))
		})
	}
}

func TestCommandGoAccountToDTOContract(t *testing.T) {
	account := model.CommandGoAccount{
		Id:                  12,
		Name:                "alpha",
		ApiKey:              "user_abcdefghijklmnopqrstuvwxyz",
		Status:              model.CommandGoAccountStatusNoQuota,
		ConsecutiveFailures: 3,
		LastError:           "quota exhausted",
		LastUsedAt:          100,
		LastRefreshedAt:     200,
		PlanId:              "individual-go",
		QuotaAvailable:      false,
		Credits:             `{"monthly":10,"purchased":2,"free":1,"total_remaining":13}`,
		WindowUsage:         `{"five_hour":{"used":1,"cap":10,"percent":10,"reset_at":300,"used_usd":1.4,"cap_usd":14},"weekly":{"used":2,"cap":20,"percent":10,"reset_at":400},"monthly":{"used":0.8,"cap":100,"percent":0.8,"remaining":99.2,"total":100,"reset_at":500,"used_usd":0.8,"cap_usd":100,"remaining_usd":99.2}}`,
	}

	dto := commandGoAccountToDTO(account)

	assert.Equal(t, uint(12), dto.Id)
	assert.Equal(t, "user_****wxyz", dto.KeyMask)
	assert.Equal(t, model.CommandGoAccountStatusNoQuota, dto.Status)
	assert.Equal(t, 3, dto.ConsecutiveFailures)
	assert.Equal(t, "quota exhausted", dto.LastError)
	assert.Equal(t, "individual-go", dto.PlanId)
	assert.False(t, dto.QuotaAvailable)
	assert.Equal(t, 13.0, dto.Credits.TotalRemaining)
	assert.Equal(t, 2.0, dto.Credits.Purchased)
	assert.Equal(t, 1.0, dto.Windows.FiveHour.Used)
	assert.Equal(t, 10.0, dto.Windows.FiveHour.Cap)
	assert.Equal(t, 20.0, dto.Windows.Weekly.Cap)
	assert.Equal(t, 99.2, dto.Windows.Monthly.Remaining)
	assert.Equal(t, 100.0, dto.Windows.Monthly.Total)
	assert.Equal(t, int64(500), dto.Windows.Monthly.ResetAt)
	// 美元等值原样透出，前端据此显示 USD 进度条。
	assert.Equal(t, 14.0, dto.Windows.FiveHour.CapUSD)
	assert.Equal(t, 1.4, dto.Windows.FiveHour.UsedUSD)
	assert.Equal(t, 100.0, dto.Windows.Monthly.CapUSD)
	assert.Equal(t, 0.8, dto.Windows.Monthly.UsedUSD)
	assert.Equal(t, 99.2, dto.Windows.Monthly.RemainingUSD)
}

func TestCommandGoAccountToDTOToleratesInvalidSnapshots(t *testing.T) {
	dto := commandGoAccountToDTO(model.CommandGoAccount{Id: 1, Credits: "not-json", WindowUsage: "{"})
	assert.Equal(t, uint(1), dto.Id)
	assert.Zero(t, dto.Credits.TotalRemaining)
	assert.Zero(t, dto.Windows.FiveHour.Cap)
}

func TestClassifyCommandGoFailure(t *testing.T) {
	tests := []struct {
		name        string
		statusCode  int
		message     string
		code        string
		wantNoQuota bool
	}{
		{name: "402 always no_quota", statusCode: http.StatusPaymentRequired, message: "anything", wantNoQuota: true},
		{name: "429 with quota wording", statusCode: http.StatusTooManyRequests, message: "Quota exceeded for this plan", wantNoQuota: true},
		{name: "429 rate limited code", statusCode: http.StatusTooManyRequests, code: "RATE_LIMITED", wantNoQuota: true},
		{name: "400 insufficient credits", statusCode: http.StatusBadRequest, message: "Insufficient credits", wantNoQuota: true},
		{name: "400 usage exceeded code", statusCode: http.StatusBadRequest, code: "USAGE_EXCEEDED", wantNoQuota: true},
		{name: "400 quota exceeded code", statusCode: http.StatusBadRequest, code: "QUOTA_EXCEEDED", wantNoQuota: true},
		{name: "400 insufficient quota code", statusCode: http.StatusBadRequest, code: "INSUFFICIENT_QUOTA", wantNoQuota: true},
		{name: "400 plain validation", statusCode: http.StatusBadRequest, message: "invalid model", wantNoQuota: false},
		{name: "401 auth is ordinary failure", statusCode: http.StatusUnauthorized, message: "invalid key", wantNoQuota: false},
		{name: "401 ignores quota code", statusCode: http.StatusUnauthorized, code: "USAGE_EXCEEDED", wantNoQuota: false},
		{name: "403 auth is ordinary failure", statusCode: http.StatusForbidden, message: "forbidden", wantNoQuota: false},
		{name: "500 is ordinary failure", statusCode: http.StatusInternalServerError, message: "boom", wantNoQuota: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantNoQuota, classifyCommandGoFailure(tt.statusCode, tt.message, tt.code))
		})
	}
}

func TestCommandGoAttemptAccountNilSafe(t *testing.T) {
	// Non-Command Go relay attempts carry no pool account; the attribution
	// helpers must be no-ops instead of panicking.
	var account *commandGoAttemptAccount
	require.NotPanics(t, func() {
		account.recordSuccess()
		account.recordFailure(nil, 0)
	})
}

func TestValidateCommandGoRequestParams(t *testing.T) {
	assert.Error(t, validateCommandGoRecoverRequest(nil))
	assert.NoError(t, validateCommandGoRecoverRequest([]uint{1}))

	assert.Error(t, validateCommandGoDeleteRequest(nil, ""))
	assert.Error(t, validateCommandGoDeleteRequest(nil, "active"))
	assert.NoError(t, validateCommandGoDeleteRequest(nil, model.CommandGoAccountStatusError))
	assert.NoError(t, validateCommandGoDeleteRequest(nil, model.CommandGoAccountStatusNoQuota))
	assert.NoError(t, validateCommandGoDeleteRequest([]uint{7}, ""))
}

func TestResolveCommandGoChannelValidatesType(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	createCommandGoControllerTestChannel(t, 7101, constant.ChannelTypeCommandGo)
	createCommandGoControllerTestChannel(t, 7102, constant.ChannelTypeOpenAI)
	createCommandGoControllerTestChannel(t, 7103, constant.ChannelTypeCommand)

	ctx, recorder := newCommandGoHandlerContext(t, http.MethodGet, "/channel/7101/commandgo/accounts", "", gin.Params{{Key: "id", Value: "7101"}})
	channel, ok := resolveCommandGoChannel(ctx)
	require.True(t, ok)
	require.NotNil(t, channel)
	assert.Equal(t, 7101, channel.Id)

	// Command (62) shares the same account pool table, so its handlers work too.
	ctx, recorder = newCommandGoHandlerContext(t, http.MethodGet, "/channel/7103/commandgo/accounts", "", gin.Params{{Key: "id", Value: "7103"}})
	channel, ok = resolveCommandGoChannel(ctx)
	require.True(t, ok)
	require.NotNil(t, channel)
	assert.Equal(t, 7103, channel.Id)

	ctx, recorder = newCommandGoHandlerContext(t, http.MethodGet, "/channel/7102/commandgo/accounts", "", gin.Params{{Key: "id", Value: "7102"}})
	channel, ok = resolveCommandGoChannel(ctx)
	assert.False(t, ok)
	assert.Nil(t, channel)
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "not a Command or Command Go channel")

	ctx, recorder = newCommandGoHandlerContext(t, http.MethodGet, "/channel/9999/commandgo/accounts", "", gin.Params{{Key: "id", Value: "9999"}})
	_, ok = resolveCommandGoChannel(ctx)
	assert.False(t, ok)
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
}

func TestCommandGoDeleteHandlerRejectsEmptySelection(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	createCommandGoControllerTestChannel(t, 7201, constant.ChannelTypeCommandGo)

	ctx, recorder := newCommandGoHandlerContext(t, http.MethodPost, "/channel/7201/commandgo/accounts/delete", `{}`, gin.Params{{Key: "id", Value: "7201"}})
	DeleteCommandGoAccounts(ctx)
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "ids is required")
}

func TestCommandGoRecoverHandlerRejectsEmptyIds(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	createCommandGoControllerTestChannel(t, 7202, constant.ChannelTypeCommandGo)

	ctx, recorder := newCommandGoHandlerContext(t, http.MethodPost, "/channel/7202/commandgo/accounts/recover", `{"ids":[]}`, gin.Params{{Key: "id", Value: "7202"}})
	RecoverCommandGoAccounts(ctx)
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "ids is required")
}

func TestCommandGoImportHandlerRejectsBlankText(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	createCommandGoControllerTestChannel(t, 7203, constant.ChannelTypeCommandGo)

	ctx, recorder := newCommandGoHandlerContext(t, http.MethodPost, "/channel/7203/commandgo/accounts/import", `{"text":"   "}`, gin.Params{{Key: "id", Value: "7203"}})
	ImportCommandGoAccounts(ctx)
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "text is required")
}

func TestAddChannelBatchRejectsCommandGo(t *testing.T) {
	setupCommandGoControllerTestDB(t)

	ctx, recorder := newCommandGoHandlerContext(t, http.MethodPost, "/channel/", `{"mode":"batch","channel":{"type":63,"key":"user_batch01","name":"batch"}}`, nil)
	AddChannel(ctx)
	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "账号池")
	assert.Contains(t, recorder.Body.String(), `"success":false`)
}

func TestDeleteChannelCascadesCommandGoAccounts(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	createCommandGoControllerTestChannel(t, 7301, constant.ChannelTypeCommandGo)
	account := &model.CommandGoAccount{ChannelId: 7301, Name: "a", ApiKey: "user_cascade01", Status: model.CommandGoAccountStatusActive}
	require.NoError(t, model.DB.Create(account).Error)

	channel := model.Channel{Id: 7301}
	require.NoError(t, channel.Delete())

	var count int64
	require.NoError(t, model.DB.Model(&model.CommandGoAccount{}).Where("channel_id = ?", 7301).Count(&count).Error)
	assert.Zero(t, count)
}

func TestBatchDeleteChannelsCascadesCommandGoAccounts(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	createCommandGoControllerTestChannel(t, 7302, constant.ChannelTypeCommandGo)
	createCommandGoControllerTestChannel(t, 7303, constant.ChannelTypeCommandGo)
	for _, account := range []*model.CommandGoAccount{
		{ChannelId: 7302, Name: "a", ApiKey: "user_cascade02"},
		{ChannelId: 7303, Name: "b", ApiKey: "user_cascade03"},
	} {
		require.NoError(t, model.DB.Create(account).Error)
	}

	deleted, err := model.BatchDeleteChannels([]int{7302, 7303})
	require.NoError(t, err)
	assert.EqualValues(t, 2, deleted)

	var count int64
	require.NoError(t, model.DB.Model(&model.CommandGoAccount{}).Where("channel_id IN ?", []int{7302, 7303}).Count(&count).Error)
	assert.Zero(t, count)
}

func TestCopyCommandGoAccounts(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	createCommandGoControllerTestChannel(t, 7304, constant.ChannelTypeCommandGo)
	require.NoError(t, model.DB.Create(&model.CommandGoAccount{
		ChannelId: 7304, Name: "source", ApiKey: "user_copytest01", Status: model.CommandGoAccountStatusActive, QuotaAvailable: true, LastUsedAt: 123,
	}).Error)

	require.NoError(t, model.CopyCommandGoAccounts(7304, 7305))
	accounts, err := model.ListCommandGoAccountsByChannel(7305)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	assert.Equal(t, "source", accounts[0].Name)
	assert.Equal(t, "user_copytest01", accounts[0].ApiKey)
	assert.Zero(t, accounts[0].LastUsedAt)
	assert.True(t, accounts[0].QuotaAvailable)
}

// Command (62) shares the same pool table, so importing accounts through the
// pool endpoints and cascading them on channel delete must work identically.
func TestCommandChannelPoolImportRefreshAndCascade(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	baseURL := "https://api.commandcode.ai/provider/v1"
	channel := &model.Channel{
		Id:      7601,
		Type:    constant.ChannelTypeCommand,
		Key:     "",
		Name:    "command-pool",
		BaseURL: &baseURL,
		Status:  common.ChannelStatusEnabled,
	}
	require.NoError(t, model.DB.Create(channel).Error)
	require.NoError(t, model.DB.Create(&model.Ability{
		Group:     "default",
		Model:     "claude-sonnet-5",
		ChannelId: channel.Id,
		Enabled:   true,
	}).Error)

	ctx, recorder := newCommandGoHandlerContext(t, http.MethodPost, "/channel/7601/commandgo/accounts/import",
		`{"text":"user_command01 user_command02"}`, gin.Params{{Key: "id", Value: "7601"}})
	ImportCommandGoAccounts(ctx)
	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"success":true`)

	accounts, err := model.ListCommandGoAccountsByChannel(channel.Id)
	require.NoError(t, err)
	require.Len(t, accounts, 2)

	// Importing accounts switches the channel into pool mode.
	stored, err := model.GetChannelById(channel.Id, true)
	require.NoError(t, err)
	assert.True(t, model.ChannelUsesCommandAccountPool(stored))

	// Deleting the channel cascades the pool accounts and the abilities.
	require.NoError(t, stored.Delete())

	var accountCount int64
	require.NoError(t, model.DB.Model(&model.CommandGoAccount{}).Where("channel_id = ?", channel.Id).Count(&accountCount).Error)
	assert.Zero(t, accountCount)

	var abilityCount int64
	require.NoError(t, model.DB.Model(&model.Ability{}).Where("channel_id = ?", channel.Id).Count(&abilityCount).Error)
	assert.Zero(t, abilityCount)
}

// Cloning a pooled Command (62) channel copies its accounts together with the
// channel row, so both channels serve the same account set.
func TestCloneCommandChannelCopiesPoolAccounts(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	createCommandGoControllerTestChannel(t, 7602, constant.ChannelTypeCommand)
	require.NoError(t, model.DB.Create(&model.CommandGoAccount{
		ChannelId: 7602, Name: "pooled", ApiKey: "user_clone6201", Status: model.CommandGoAccountStatusActive,
	}).Error)

	clone := &model.Channel{Type: constant.ChannelTypeCommand, Key: "channel-key", Name: "clone", Status: common.ChannelStatusEnabled, Models: "claude-sonnet-5"}
	require.NoError(t, clone.InsertWithCommandGoAccounts(7602))

	accounts, err := model.ListCommandGoAccountsByChannel(clone.Id)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	assert.Equal(t, "user_clone6201", accounts[0].ApiKey)
}

// A pooled Command (62) channel keeps no channel-level usage rows, so the
// snapshot must flag the pool for clients and a single-key 62 channel must keep
// reporting its own windows.
func TestGetCommandChannelUsageSnapshotFlagsPooledCommandChannel(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	require.NoError(t, model.DB.Create(&model.Channel{
		Id: 7603, Type: constant.ChannelTypeCommand, Key: "", Name: "pooled-62",
		Status: common.ChannelStatusEnabled, Models: command.Model,
	}).Error)
	require.NoError(t, model.DB.Create(&model.CommandGoAccount{
		ChannelId: 7603, Name: "pooled", ApiKey: "user_snapshot6201", Status: model.CommandGoAccountStatusActive,
	}).Error)
	require.NoError(t, model.DB.Create(&model.Channel{
		Id: 7604, Type: constant.ChannelTypeCommand, Key: "channel-key", Name: "single-key-62",
		Status: common.ChannelStatusEnabled, Models: command.Model,
	}).Error)

	tests := []struct {
		name      string
		channelID int
		pooled    bool
	}{
		{name: "pooled channel", channelID: 7603, pooled: true},
		{name: "single-key channel", channelID: 7604, pooled: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, recorder := newCommandGoHandlerContext(t, http.MethodGet, "/channel/usage", "",
				gin.Params{{Key: "id", Value: strconv.Itoa(tt.channelID)}})

			GetCommandChannelUsage(ctx)

			var response struct {
				Success bool                       `json:"success"`
				Data    model.CommandUsageSnapshot `json:"data"`
				Message string                     `json:"message"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
			require.True(t, response.Success, response.Message)
			assert.Equal(t, tt.pooled, response.Data.Pooled)
		})
	}
}

// A channel-level override on a pooled Command (62) channel would write rows
// nothing reads, so the endpoint refuses it; a single-key 62 channel keeps the
// historical behaviour.
func TestSetCommandChannelUsageOverrideRefusesPooledCommandChannel(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	// The success path records a management audit, which looks the operator up
	// through the user cache and writes to the log database. Pin both to this
	// test's SQLite database so the case never depends on ambient Redis or log
	// database configuration.
	previousRedis := common.RedisEnabled
	common.RedisEnabled = false
	previousLogDB := model.LOG_DB
	model.LOG_DB = model.DB
	t.Cleanup(func() {
		common.RedisEnabled = previousRedis
		model.LOG_DB = previousLogDB
	})
	require.NoError(t, model.DB.AutoMigrate(&model.Log{}))
	require.NoError(t, model.DB.Create(&model.Channel{
		Id: 7605, Type: constant.ChannelTypeCommand, Key: "", Name: "pooled-62",
		Status: common.ChannelStatusEnabled, Models: command.Model,
	}).Error)
	require.NoError(t, model.DB.Create(&model.CommandGoAccount{
		ChannelId: 7605, Name: "pooled", ApiKey: "user_override6201", Status: model.CommandGoAccountStatusActive,
	}).Error)
	require.NoError(t, model.DB.Create(&model.Channel{
		Id: 7606, Type: constant.ChannelTypeCommand, Key: "channel-key", Name: "single-key-62",
		Status: common.ChannelStatusEnabled, Models: command.Model,
	}).Error)

	body := `{"five_hour_used_usd":0.5,"week_used_usd":0.5,"month_used_usd":0.5,"pool_used_usd":1.5}`

	ctx, recorder := newCommandGoHandlerContext(t, http.MethodPut, "/channel/usage", body,
		gin.Params{{Key: "id", Value: "7605"}})
	SetCommandChannelUsageOverride(ctx)
	assert.Contains(t, recorder.Body.String(), "managed by the shared account pool")

	var pooledRows int64
	require.NoError(t, model.DB.Model(&model.CommandChannelUsage{}).Where("channel_id = ?", 7605).Count(&pooledRows).Error)
	assert.Zero(t, pooledRows, "a refused override must not create channel usage rows")

	ctx, recorder = newCommandGoHandlerContext(t, http.MethodPut, "/channel/usage", body,
		gin.Params{{Key: "id", Value: "7606"}})
	SetCommandChannelUsageOverride(ctx)
	assert.Contains(t, recorder.Body.String(), `"success":true`)

	var stored model.CommandChannelUsage
	require.NoError(t, model.DB.Where("channel_id = ?", 7606).First(&stored).Error)
	assert.Equal(t, int64(500000), stored.FiveHourUsed)
}

func TestGetCommandGoAccountKeyReturnsFullKey(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	createCommandGoControllerTestChannel(t, 7801, constant.ChannelTypeCommandGo)
	account := &model.CommandGoAccount{
		ChannelId: 7801, Name: "alpha", ApiKey: "user_fullkey0123456789",
	}
	require.NoError(t, model.DB.Create(account).Error)

	accountID := strconv.Itoa(int(account.Id))
	ctx, recorder := newCommandGoHandlerContext(t, http.MethodPost,
		"/channel/7801/commandgo/accounts/"+accountID+"/key", "",
		gin.Params{{Key: "id", Value: "7801"}, {Key: "accountId", Value: accountID}})
	GetCommandGoAccountKey(ctx)

	require.Equal(t, http.StatusOK, recorder.Code)
	var body struct {
		Success bool `json:"success"`
		Data    struct {
			Key string `json:"key"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	assert.True(t, body.Success)
	assert.Equal(t, "user_fullkey0123456789", body.Data.Key)
}

func TestGetCommandGoAccountKeyScopesToChannel(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	createCommandGoControllerTestChannel(t, 7802, constant.ChannelTypeCommandGo)
	createCommandGoControllerTestChannel(t, 7803, constant.ChannelTypeCommandGo)
	foreign := &model.CommandGoAccount{
		ChannelId: 7803, Name: "foreign", ApiKey: "user_foreign0123456789",
	}
	require.NoError(t, model.DB.Create(foreign).Error)

	// Asking channel 7802 for an account that belongs to 7803 must not leak it.
	accountID := strconv.Itoa(int(foreign.Id))
	ctx, recorder := newCommandGoHandlerContext(t, http.MethodPost,
		"/channel/7802/commandgo/accounts/"+accountID+"/key", "",
		gin.Params{{Key: "id", Value: "7802"}, {Key: "accountId", Value: accountID}})
	GetCommandGoAccountKey(ctx)

	assert.Equal(t, http.StatusNotFound, recorder.Code)
	assert.NotContains(t, recorder.Body.String(), "user_foreign0123456789")
}

func TestGetCommandGoAccountKeyRejectsNonPoolChannel(t *testing.T) {
	setupCommandGoControllerTestDB(t)
	createCommandGoControllerTestChannel(t, 7804, constant.ChannelTypeOpenAI)

	ctx, recorder := newCommandGoHandlerContext(t, http.MethodPost,
		"/channel/7804/commandgo/accounts/1/key", "",
		gin.Params{{Key: "id", Value: "7804"}, {Key: "accountId", Value: "1"}})
	GetCommandGoAccountKey(ctx)

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.NotContains(t, recorder.Body.String(), `"key"`)
}
