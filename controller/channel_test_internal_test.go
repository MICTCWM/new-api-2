package controller

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/relay/channel/command"
	"github.com/QuantumNous/new-api/relay/channel/commandgo"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateChannelProxy(t *testing.T) {
	tests := []struct {
		name    string
		proxy   string
		wantErr bool
	}{
		{name: "empty"},
		{name: "http", proxy: "http://proxy.example:8080"},
		{name: "https", proxy: "https://proxy.example:8443"},
		{name: "socks5", proxy: "socks5://proxy.example"},
		{name: "socks5h", proxy: "socks5h://proxy.example:1080/"},
		{name: "unsupported", proxy: "ftp://proxy.example", wantErr: true},
		{name: "path", proxy: "socks5://proxy.example:1080/path", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setting, err := common.Marshal(dto.ChannelSettings{Proxy: test.proxy})
			require.NoError(t, err)
			channel := &model.Channel{
				Type:    constant.ChannelTypeOpenAI,
				Setting: common.GetPointer(string(setting)),
			}

			err = validateChannel(channel, false)

			if test.wantErr {
				require.ErrorContains(t, err, "invalid channel proxy")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestValidateChannelRejectsSelfFallbackReference(t *testing.T) {
	// fallback_sequence 不允许引用渠道自身：会造成循环依赖。
	channel := &model.Channel{
		Id:               3,
		Type:             constant.ChannelTypeOpenAI,
		FallbackSequence: "1,3",
	}
	require.ErrorContains(t, validateChannel(channel, false), "不允许包含渠道自身 id")

	// 引用其它渠道、且不包含自身时校验通过。
	valid := &model.Channel{
		Id:               3,
		Type:             constant.ChannelTypeOpenAI,
		FallbackSequence: "1,5",
	}
	require.NoError(t, validateChannel(valid, false))
}

func TestValidateChannelRequiresNewAPIBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		baseURL *string
		wantErr bool
	}{
		{name: "missing", wantErr: true},
		{name: "blank", baseURL: common.GetPointer("  "), wantErr: true},
		{name: "configured", baseURL: common.GetPointer("https://new-api.example")},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			channel := &model.Channel{
				Type:    constant.ChannelTypeNewAPI,
				BaseURL: test.baseURL,
			}

			err := validateChannel(channel, false)

			if test.wantErr {
				require.ErrorContains(t, err, "New API channel base URL cannot be empty")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestNewAPIChannelRegistration(t *testing.T) {
	apiType, ok := common.ChannelType2APIType(constant.ChannelTypeNewAPI)

	require.True(t, ok)
	assert.Equal(t, constant.APITypeNewAPI, apiType)
	assert.Equal(t, "New API", constant.GetChannelTypeName(constant.ChannelTypeNewAPI))
	require.Greater(t, len(constant.ChannelBaseURLs), constant.ChannelTypeNewAPI)
	assert.Empty(t, constant.ChannelBaseURLs[constant.ChannelTypeNewAPI])
}

func TestValidateOpencodeChannelNormalizesFixedConfiguration(t *testing.T) {
	channel := &model.Channel{
		Type:   constant.ChannelTypeOpencode,
		Key:    "opencode-key",
		Models: "",
	}

	require.NoError(t, validateChannel(channel, true))
	assert.Equal(t, "deepseek-v4-flash", channel.Models)
	require.NotNil(t, channel.BaseURL)
	assert.Equal(t, "https://opencode.ai/zen/go/v1/chat/completions", *channel.BaseURL)
}

func TestValidateOpencodeUpdateAllowsExistingKeyOmission(t *testing.T) {
	channel := &model.Channel{
		Type:   constant.ChannelTypeOpencode,
		Models: "deepseek-v4-flash",
	}

	require.NoError(t, validateChannel(channel, false))
	require.NotNil(t, channel.BaseURL)
	assert.Equal(t, "deepseek-v4-flash", channel.Models)
}

func TestValidateOpencodeChannelAllowsModelMappingSources(t *testing.T) {
	mapping := `{"client-model":"deepseek-v4-flash"}`
	channel := &model.Channel{
		Type:         constant.ChannelTypeOpencode,
		Key:          "opencode-key",
		Models:       "deepseek-v4-flash,client-model",
		ModelMapping: &mapping,
	}

	require.NoError(t, validateChannel(channel, true))
	assert.Equal(t, "deepseek-v4-flash,client-model", channel.Models)
}

func TestValidateOpencodeChannelRequiresFixedModelWithMappingSources(t *testing.T) {
	mapping := `{"client-model":"deepseek-v4-flash"}`
	channel := &model.Channel{
		Type:         constant.ChannelTypeOpencode,
		Key:          "opencode-key",
		Models:       "client-model",
		ModelMapping: &mapping,
	}

	require.ErrorContains(t, validateChannel(channel, true), "must include deepseek-v4-flash, glm-5.3-flash, deepseek-v4.1-flash, or deepseek-v4-pro")
}

func TestValidateOpencodeChannelAllowsGlmModel(t *testing.T) {
	channel := &model.Channel{
		Type:   constant.ChannelTypeOpencode,
		Key:    "opencode-key",
		Models: "glm-5.3-flash",
	}

	require.NoError(t, validateChannel(channel, true))
	assert.Equal(t, "glm-5.3-flash", channel.Models)
}

func TestValidateOpencodeChannelAllowsBothNativeModels(t *testing.T) {
	channel := &model.Channel{
		Type:   constant.ChannelTypeOpencode,
		Key:    "opencode-key",
		Models: "deepseek-v4-flash,glm-5.3-flash",
	}

	require.NoError(t, validateChannel(channel, true))
	assert.Equal(t, "deepseek-v4-flash,glm-5.3-flash", channel.Models)
}

func TestValidateOpencodeChannelAllowsNewNativeModels(t *testing.T) {
	channel := &model.Channel{
		Type:   constant.ChannelTypeOpencode,
		Key:    "opencode-key",
		Models: "deepseek-v4.1-flash,deepseek-v4-pro",
	}

	require.NoError(t, validateChannel(channel, true))
	assert.Equal(t, "deepseek-v4.1-flash,deepseek-v4-pro", channel.Models)
}

func TestValidateOpencodeChannelRejectsUnmappedModels(t *testing.T) {
	mapping := `{"client-model":"deepseek-v4-flash"}`
	channel := &model.Channel{
		Type:         constant.ChannelTypeOpencode,
		Key:          "opencode-key",
		Models:       "deepseek-v4-flash,unsupported-model",
		ModelMapping: &mapping,
	}

	require.ErrorContains(t, validateChannel(channel, true), "model mapping source models")
}

func TestValidateCommandChannelNormalizesFixedConfiguration(t *testing.T) {
	channel := &model.Channel{
		Type:   constant.ChannelTypeCommand,
		Key:    "command-key",
		Models: "",
	}

	require.NoError(t, validateChannel(channel, true))
	assert.Equal(t, "deepseek/deepseek-v4-flash", channel.Models)
	require.NotNil(t, channel.BaseURL)
	assert.Equal(t, "https://api.commandcode.ai/provider/v1", *channel.BaseURL)
}

func TestValidateCommandChannelAllowsModelMappingSources(t *testing.T) {
	mapping := `{"client-model":"deepseek/deepseek-v4-flash"}`
	channel := &model.Channel{
		Type:         constant.ChannelTypeCommand,
		Key:          "command-key",
		Models:       "deepseek/deepseek-v4-flash,client-model",
		ModelMapping: &mapping,
	}

	require.NoError(t, validateChannel(channel, true))
	assert.Equal(t, "deepseek/deepseek-v4-flash,client-model", channel.Models)
}

func TestValidateCommandChannelModelCombinations(t *testing.T) {
	tests := []struct {
		name   string
		models string
		want   string
	}{
		{name: "v4 flash only", models: command.Model, want: command.Model},
		{name: "v41 flash only", models: command.V41Model, want: command.V41Model},
		{name: "v4 flash with pro", models: command.Model + "," + command.ProModel, want: command.Model + "," + command.ProModel},
		{name: "v41 flash with v4 flash", models: command.V41Model + "," + command.Model, want: command.V41Model + "," + command.Model},
		{name: "v41 flash with pro", models: command.V41Model + "," + command.ProModel, want: command.V41Model + "," + command.ProModel},
		{name: "v4 flash with pro and v41 flash", models: command.Model + "," + command.ProModel + "," + command.V41Model, want: command.Model + "," + command.ProModel + "," + command.V41Model},
		// Command (62) is opened up to the whole provider/v1 catalogue: no model
		// has to be a fixed native model any more.
		{name: "pro only", models: command.ProModel, want: command.ProModel},
		{name: "unknown model only", models: "unknown-model", want: "unknown-model"},
		{name: "catalogued model from another vendor", models: "claude-sonnet-5", want: "claude-sonnet-5"},
		{name: "models with surrounding spaces are trimmed", models: " claude-opus-5 , claude-haiku-5-5 ", want: "claude-opus-5,claude-haiku-5-5"},
		{name: "duplicates are collapsed", models: "claude-opus-5,claude-opus-5", want: "claude-opus-5"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := &model.Channel{
				Type:   constant.ChannelTypeCommand,
				Key:    "command-key",
				Models: tt.models,
			}

			require.NoError(t, validateChannel(channel, true))
			assert.Equal(t, tt.want, channel.Models)
		})
	}
}

func TestValidateCommandChannelAllowsAnyModelWithoutMapping(t *testing.T) {
	channel := &model.Channel{
		Type:   constant.ChannelTypeCommand,
		Key:    "command-key",
		Models: "gpt-6-astra,deepseek/deepseek-v4-flash",
	}

	require.NoError(t, validateChannel(channel, true))
	assert.Equal(t, "gpt-6-astra,deepseek/deepseek-v4-flash", channel.Models)
	require.NotNil(t, channel.BaseURL)
	assert.Equal(t, command.BaseURL, *channel.BaseURL)
}

func TestValidateCommandChannelRequiresAtLeastOneModel(t *testing.T) {
	// An empty model list is backfilled with the default model so the channel
	// stays usable.
	backfilled := &model.Channel{
		Type:   constant.ChannelTypeCommand,
		Key:    "command-key",
		Models: "",
	}
	require.NoError(t, validateChannel(backfilled, true))
	assert.Equal(t, command.Model, backfilled.Models)

	// A model list made only of separators/whitespace has no usable model.
	empty := &model.Channel{
		Type:   constant.ChannelTypeCommand,
		Key:    "command-key",
		Models: " , ",
	}
	require.ErrorContains(t, validateChannel(empty, true), "must have at least one model")
}

func TestValidateCommandChannelAcceptsEmptyKey(t *testing.T) {
	// Both Command (62) and Command Go (63) take their keys from the shared
	// account pool, so an empty key is valid when the channel is created.
	tests := []struct {
		name        string
		channelType int
		models      string
	}{
		{name: "command", channelType: constant.ChannelTypeCommand, models: "claude-sonnet-5"},
		{name: "command go", channelType: constant.ChannelTypeCommandGo, models: commandgo.Model},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := &model.Channel{Type: tt.channelType, Key: "", Models: tt.models}
			require.NoError(t, validateChannel(channel, true))
		})
	}

	// Opencode (61) still manages keys per channel and must reject an empty key.
	opencode := &model.Channel{
		Type:   constant.ChannelTypeOpencode,
		Key:    "",
		Models: "deepseek-v4-flash",
	}
	require.ErrorContains(t, validateChannel(opencode, true), "opencode API key cannot be empty")
}

func TestValidateCommandChannelAcceptsMappingSourceAsOnlyModel(t *testing.T) {
	mapping := `{"client-model":"deepseek/deepseek-v4-flash"}`
	channel := &model.Channel{
		Type:         constant.ChannelTypeCommand,
		Key:          "command-key",
		Models:       "client-model",
		ModelMapping: &mapping,
	}

	// A mapping source is a legitimate client-facing model, and Command (62) no
	// longer requires a fixed native model alongside it.
	require.NoError(t, validateChannel(channel, true))
	assert.Equal(t, "client-model", channel.Models)
}

func TestValidateCommandChannelKeepsModelMappingJSONValidation(t *testing.T) {
	mapping := `{"client-model":`
	channel := &model.Channel{
		Type:         constant.ChannelTypeCommand,
		Key:          "command-key",
		Models:       "client-model",
		ModelMapping: &mapping,
	}

	require.ErrorContains(t, validateChannel(channel, true), "model mapping must be valid JSON")
}

func TestResponsesCompactChannelSupport(t *testing.T) {
	tests := []struct {
		name        string
		channelType int
		apiType     int
		want        bool
	}{
		{name: "OpenAI", channelType: constant.ChannelTypeOpenAI, apiType: constant.APITypeOpenAI, want: true},
		{name: "Azure", channelType: constant.ChannelTypeAzure, apiType: constant.APITypeOpenAI, want: true},
		{name: "Codex", channelType: constant.ChannelTypeCodex, apiType: constant.APITypeCodex, want: true},
		{name: "Advanced Custom", channelType: constant.ChannelTypeAdvancedCustom, apiType: constant.APITypeAdvancedCustom, want: true},
		{name: "Sub2API", channelType: constant.ChannelTypeSub2API, apiType: constant.APITypeSub2API, want: true},
		{name: "New API", channelType: constant.ChannelTypeNewAPI, apiType: constant.APITypeNewAPI, want: true},
		{name: "Anthropic", channelType: constant.ChannelTypeAnthropic, apiType: constant.APITypeAnthropic, want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, common.SupportsResponsesCompact(test.channelType, test.apiType))
		})
	}
}

func TestMultiprotocolGatewayEndpointTypes(t *testing.T) {
	want := []constant.EndpointType{
		constant.EndpointTypeOpenAI,
		constant.EndpointTypeOpenAIResponse,
		constant.EndpointTypeOpenAIResponseCompact,
		constant.EndpointTypeAnthropic,
		constant.EndpointTypeGemini,
		constant.EndpointTypeOpenAIAlphaSearch,
	}

	assert.Equal(t, want, common.GetEndpointTypesByChannelType(constant.ChannelTypeNewAPI, "gpt-5"))
	assert.Equal(t, want, common.GetEndpointTypesByChannelType(constant.ChannelTypeSub2API, "gpt-5"))
}

func TestCopyChannelRejectsInvalidLegacyProxySettings(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	settingBytes, err := common.Marshal(dto.ChannelSettings{
		Proxy: "socks5://proxy.example/legacy-path",
	})
	require.NoError(t, err)
	setting := string(settingBytes)
	origin := &model.Channel{
		Type:    constant.ChannelTypeOpenAI,
		Name:    "legacy proxy channel",
		Key:     "test-key",
		Models:  "gpt-test",
		Group:   "default",
		Setting: &setting,
	}
	require.NoError(t, db.Create(origin).Error)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Params = gin.Params{{Key: "id", Value: fmt.Sprintf("%d", origin.Id)}}
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/channel/copy", nil)

	CopyChannel(ctx)

	assert.Contains(t, recorder.Body.String(), "invalid channel settings")
	var channelCount int64
	require.NoError(t, db.Model(&model.Channel{}).Count(&channelCount).Error)
	assert.Equal(t, int64(1), channelCount)
}

func TestDeleteChannelResetsProxyCacheWhenPreReadFails(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}))
	service.ResetProxyClientCache()
	t.Cleanup(service.ResetProxyClientCache)

	proxyURL := "http://proxy.example:8080"
	beforeDelete, err := service.GetHttpClientWithProxy(proxyURL)
	require.NoError(t, err)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Params = gin.Params{{Key: "id", Value: "999999"}}
	ctx.Request = httptest.NewRequest(http.MethodDelete, "/api/channel/999999", nil)

	DeleteChannel(ctx)

	assert.Contains(t, recorder.Body.String(), `"success":true`)
	afterDelete, err := service.GetHttpClientWithProxy(proxyURL)
	require.NoError(t, err)
	assert.NotSame(t, beforeDelete, afterDelete)
}

func TestDeleteChannelBatchReportsAndAuditsActualDeletedCount(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}))
	channel := &model.Channel{Name: "existing", Key: "test-key"}
	require.NoError(t, db.Create(channel).Error)

	requestBody, err := common.Marshal(ChannelBatch{Ids: []int{channel.Id, 999999}})
	require.NoError(t, err)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodDelete, "/api/channel/batch", bytes.NewReader(requestBody))
	ctx.Request.Header.Set("Content-Type", "application/json")

	DeleteChannelBatch(ctx)

	var response struct {
		Success bool  `json:"success"`
		Data    int64 `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.True(t, response.Success)
	assert.Equal(t, int64(1), response.Data)

	var auditLog model.Log
	require.NoError(t, db.Order("id desc").First(&auditLog).Error)
	var auditData struct {
		Operation struct {
			Params map[string]any `json:"params"`
		} `json:"op"`
	}
	require.NoError(t, common.UnmarshalJsonStr(auditLog.Other, &auditData))
	assert.Equal(t, float64(1), auditData.Operation.Params["count"])
}

func TestSettleTestQuotaUsesTieredBilling(t *testing.T) {
	info := &relaycommon.RelayInfo{
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:   "tiered_expr",
			ExprString:    `param("stream") == true ? tier("stream", p * 3) : tier("base", p * 2)`,
			ExprHash:      billingexpr.ExprHashString(`param("stream") == true ? tier("stream", p * 3) : tier("base", p * 2)`),
			GroupRatio:    1,
			EstimatedTier: "stream",
			QuotaPerUnit:  common.QuotaPerUnit,
			ExprVersion:   1,
		},
		BillingRequestInput: &billingexpr.RequestInput{
			Body: []byte(`{"stream":true}`),
		},
	}

	quota, result := settleTestQuota(info, types.PriceData{
		ModelRatio:      1,
		CompletionRatio: 2,
	}, &dto.Usage{
		PromptTokens: 1000,
	})

	require.Equal(t, 1500, quota)
	require.NotNil(t, result)
	require.Equal(t, "stream", result.MatchedTier)
}

func TestBuildTestLogOtherInjectsTieredInfo(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	info := &relaycommon.RelayInfo{
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode: "tiered_expr",
			ExprString:  `tier("base", p * 2)`,
		},
		ChannelMeta: &relaycommon.ChannelMeta{},
	}
	priceData := types.PriceData{
		GroupRatioInfo: types.GroupRatioInfo{GroupRatio: 1},
	}
	usage := &dto.Usage{
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 12,
		},
	}

	requestRules := []billingexpr.RequestRuleTrace{{
		Cond:       `param("service_tier") == "fast"`,
		Multiplier: 2,
		Matched:    true,
	}}
	other := buildTestLogOther(ctx, info, priceData, usage, &billingexpr.TieredResult{
		MatchedTier:  "base",
		RequestRules: requestRules,
	})

	require.Equal(t, "tiered_expr", other["billing_mode"])
	require.Equal(t, "base", other["matched_tier"])
	require.Equal(t, requestRules, other["request_rules"])
	require.NotEmpty(t, other["expr_b64"])
}

func TestResolveChannelTestUserIDUsesRequestUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Set("id", 2)

	userID, err := resolveChannelTestUserID(ctx)

	require.NoError(t, err)
	require.Equal(t, 2, userID)
}

func TestSelectChannelsForAutomaticTestPassiveRecoveryOnlyUsesAutoDisabled(t *testing.T) {
	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusAutoDisabled},
		{Id: 3, Status: common.ChannelStatusManuallyDisabled},
	}

	selected := selectChannelsForAutomaticTest(channels, operation_setting.ChannelTestModePassiveRecovery)

	require.Len(t, selected, 1)
	require.Equal(t, 2, selected[0].Id)
}

func TestSelectChannelsForAutomaticTestScheduledSkipsManualDisabled(t *testing.T) {
	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusAutoDisabled},
		{Id: 3, Status: common.ChannelStatusManuallyDisabled},
	}

	selected := selectChannelsForAutomaticTest(channels, operation_setting.ChannelTestModeScheduledAll)

	require.Len(t, selected, 2)
	require.Equal(t, 1, selected[0].Id)
	require.Equal(t, 2, selected[1].Id)
}

func TestSelectChannelsForAutomaticTestAutoBanOnlyUsesEligibleChannels(t *testing.T) {
	autoBanEnabled := 1
	autoBanDisabled := 0
	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled, AutoBan: &autoBanEnabled},
		{Id: 2, Status: common.ChannelStatusEnabled, AutoBan: &autoBanDisabled},
		{Id: 3, Status: common.ChannelStatusAutoDisabled, AutoBan: &autoBanEnabled},
		{Id: 4, Status: common.ChannelStatusManuallyDisabled, AutoBan: &autoBanEnabled},
		{Id: 5, Status: common.ChannelStatusEnabled},
	}

	selected := selectChannelsForAutomaticTest(channels, operation_setting.ChannelTestModeAutoBanOnly)

	require.Len(t, selected, 2)
	require.Equal(t, 1, selected[0].Id)
	require.Equal(t, 3, selected[1].Id)
}

func TestRunChannelTestWorkersHonorsConfiguredConcurrency(t *testing.T) {
	originalInterval := common.RequestInterval
	common.RequestInterval = 0
	t.Cleanup(func() { common.RequestInterval = originalInterval })

	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusEnabled},
		{Id: 3, Status: common.ChannelStatusEnabled},
		{Id: 4, Status: common.ChannelStatusEnabled},
	}
	started := make(chan struct{}, len(channels))
	release := make(chan struct{})
	var active atomic.Int32
	var maxActive atomic.Int32
	progress := make([]int, 0, len(channels)+1)
	summaryResult := make(chan channelTestSummary, 1)

	go func() {
		summaryResult <- runChannelTestWorkers(
			context.Background(),
			channels,
			2,
			func(_ context.Context, _ *model.Channel) channelTestSummary {
				current := active.Add(1)
				defer active.Add(-1)
				for {
					observed := maxActive.Load()
					if current <= observed || maxActive.CompareAndSwap(observed, current) {
						break
					}
				}
				started <- struct{}{}
				<-release
				return channelTestSummary{Tested: 1, Succeeded: 1}
			},
			func(processed, _ int) {
				progress = append(progress, processed)
			},
		)
	}()

	<-started
	<-started
	select {
	case <-started:
		t.Fatal("started more channel tests than the configured concurrency")
	default:
	}
	close(release)

	summary := <-summaryResult

	assert.Equal(t, int32(2), maxActive.Load())
	assert.Equal(t, channelTestSummary{Tested: 4, Succeeded: 4}, summary)
	assert.Equal(t, []int{0, 1, 2, 3, 4}, progress)
}

func TestRunChannelTestWorkersStopsAfterCancellation(t *testing.T) {
	originalInterval := common.RequestInterval
	common.RequestInterval = 0
	t.Cleanup(func() { common.RequestInterval = originalInterval })

	ctx, cancel := context.WithCancel(context.Background())
	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusEnabled},
		{Id: 3, Status: common.ChannelStatusEnabled},
		{Id: 4, Status: common.ChannelStatusEnabled},
	}
	started := make(chan struct{}, len(channels))
	progress := make([]int, 0, 1)
	summaryResult := make(chan channelTestSummary, 1)

	go func() {
		summaryResult <- runChannelTestWorkers(
			ctx,
			channels,
			2,
			func(ctx context.Context, _ *model.Channel) channelTestSummary {
				started <- struct{}{}
				<-ctx.Done()
				return channelTestSummary{Tested: 1, Succeeded: 1}
			},
			func(processed, _ int) {
				progress = append(progress, processed)
			},
		)
	}()

	<-started
	<-started
	cancel()

	summary := <-summaryResult

	select {
	case <-started:
		t.Fatal("started another channel test after cancellation")
	default:
	}
	assert.Equal(t, channelTestSummary{Tested: 2, Succeeded: 2}, summary)
	assert.Equal(t, []int{0}, progress)
}

func TestTestAllChannelsRejectsExistingActiveTask(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.SystemTask{}, &model.SystemTaskLock{}))

	existing, err := model.CreateSystemTask(model.SystemTaskTypeChannelTest, nil, nil)
	require.NoError(t, err)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/channel/test", nil)

	TestAllChannels(ctx)

	require.Equal(t, http.StatusConflict, recorder.Code)
	require.Contains(t, recorder.Body.String(), existing.TaskID)
	require.Contains(t, recorder.Body.String(), "已有通道测试任务正在运行或等待中")
}
