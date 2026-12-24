package service

import (
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	hosttypes "github.com/QuantumNous/new-api/types"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type fakeStreamBillingSettler struct {
	settleCalls          int
	settleQuotas         []int
	settled              bool
	settleErr            error
	settleErrAfterCommit bool
}

func (s *fakeStreamBillingSettler) Settle(quota int) error {
	s.settleCalls++
	s.settleQuotas = append(s.settleQuotas, quota)
	if s.settleErr != nil {
		if s.settleErrAfterCommit {
			s.settled = true
		}
		return s.settleErr
	}
	s.settled = true
	return nil
}

func (s *fakeStreamBillingSettler) Refund(*gin.Context) {}

func (s *fakeStreamBillingSettler) NeedsRefund() bool { return !s.settled }

func (s *fakeStreamBillingSettler) GetPreConsumedQuota() int { return 0 }

func (s *fakeStreamBillingSettler) Reserve(int) error { return nil }

func (s *fakeStreamBillingSettler) IsSettled() bool { return s.settled }

func TestCaptureStreamInterruptForBilling(t *testing.T) {
	priceData := hosttypes.PriceData{
		ModelRatio:      1,
		CompletionRatio: 2,
		GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1},
	}
	snap := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprString: flatExpr}
	info := &relaycommon.RelayInfo{
		IsStream:                 true,
		RelayFormat:              types.RelayFormatOpenAI,
		FinalRequestRelayFormat:  types.RelayFormatOpenAI,
		ChannelMeta:              &relaycommon.ChannelMeta{ChannelId: 7},
		ChannelTPMReservedTokens: 500,
		PriceData:                priceData,
		TieredBillingSnapshot:    snap,
		StreamStatus:             relaycommon.NewStreamStatus(),
	}
	info.SetEstimatePromptTokens(1200)
	info.StreamStatus.MarkContentDelta()

	CaptureStreamInterruptForBilling(info)

	require.NotNil(t, info.StreamInterrupt)
	require.Equal(t, 1200, info.StreamInterrupt.InputTokens)
	require.Equal(t, 7, info.StreamInterrupt.ChannelId)
	require.Equal(t, int64(500), info.StreamInterrupt.ChannelTPMReservedTokens)
	require.Equal(t, types.RelayFormatOpenAI, info.StreamInterrupt.RelayFormat)
	require.Equal(t, priceData, info.StreamInterrupt.PriceData)
	require.Same(t, snap, info.StreamInterrupt.TieredBillingSnapshot)

	// 推理内容同样视为已产出内容。
	reasoningInfo := &relaycommon.RelayInfo{
		IsStream:     true,
		ChannelMeta:  &relaycommon.ChannelMeta{ChannelId: 7},
		StreamStatus: relaycommon.NewStreamStatus(),
	}
	reasoningInfo.StreamStatus.MarkReasoningDelta()
	CaptureStreamInterruptForBilling(reasoningInfo)
	require.NotNil(t, reasoningInfo.StreamInterrupt)

	// 无可见内容/推理内容的失败不记录快照。
	emptyInfo := &relaycommon.RelayInfo{
		IsStream:     true,
		StreamStatus: relaycommon.NewStreamStatus(),
	}
	CaptureStreamInterruptForBilling(emptyInfo)
	require.Nil(t, emptyInfo.StreamInterrupt)

	// 非流式请求不记录快照。
	nonStreamInfo := &relaycommon.RelayInfo{
		IsStream:     false,
		StreamStatus: relaycommon.NewStreamStatus(),
	}
	nonStreamInfo.StreamStatus.MarkContentDelta()
	CaptureStreamInterruptForBilling(nonStreamInfo)
	require.Nil(t, nonStreamInfo.StreamInterrupt)
}

func TestCountStreamLocalPromptTokensRecordsLocalInput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	common.SetContextKey(c, constant.ContextKeyOriginalModel, "gpt-4o")

	req := &dto.GeneralOpenAIRequest{
		Messages: []dto.Message{{Role: "user", Content: "please count the input tokens locally for this stream request"}},
	}
	info := &relaycommon.RelayInfo{
		IsStream:        true,
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "gpt-4o",
	}

	// 模拟关闭 CountToken 后入口估算为 0、只有快速 meta（无正文）的场景。
	fastMeta := &types.TokenCountMeta{TokenType: types.TokenTypeTokenizer}
	got, err := CountStreamLocalPromptTokens(c, req, fastMeta, info, false)
	require.NoError(t, err)
	require.Greater(t, got, 0)
	require.Equal(t, got, info.GetEstimatePromptTokens())

	// 已经记录过就直接复用，不重复计数。
	reused, err := CountStreamLocalPromptTokens(c, req, nil, info, false)
	require.NoError(t, err)
	require.Equal(t, got, reused)

	// 非流式请求不记录。
	nonStream := &relaycommon.RelayInfo{IsStream: false, RelayFormat: types.RelayFormatOpenAI}
	ignored, err := CountStreamLocalPromptTokens(c, req, fastMeta, nonStream, false)
	require.NoError(t, err)
	require.Zero(t, ignored)
	require.Zero(t, nonStream.GetEstimatePromptTokens())
}

func TestShouldChargeStreamInterrupt(t *testing.T) {
	streamErr := types.NewError(nil, types.ErrorCodeBadResponseBody)
	violationErr := types.NewError(nil, types.ErrorCodeViolationFeeGrokCSAM)

	baseInfo := func() *relaycommon.RelayInfo {
		return &relaycommon.RelayInfo{
			IsStream:    true,
			Billing:     &fakeStreamBillingSettler{},
			RelayFormat: types.RelayFormatOpenAI,
			StreamInterrupt: &relaycommon.StreamInterruptSnapshot{
				RelayFormat: types.RelayFormatOpenAI,
			},
		}
	}

	cases := []struct {
		name   string
		info   *relaycommon.RelayInfo
		err    *types.NewAPIError
		expect bool
	}{
		{
			name:   "stream interrupted charges",
			info:   baseInfo(),
			err:    streamErr,
			expect: true,
		},
		{
			name: "non stream does not charge",
			info: func() *relaycommon.RelayInfo {
				info := baseInfo()
				info.IsStream = false
				return info
			}(),
			err:    streamErr,
			expect: false,
		},
		{
			name: "missing billing session does not charge",
			info: func() *relaycommon.RelayInfo {
				info := baseInfo()
				info.Billing = nil
				return info
			}(),
			err:    streamErr,
			expect: false,
		},
		{
			name: "missing interrupt snapshot does not charge",
			info: func() *relaycommon.RelayInfo {
				info := baseInfo()
				info.StreamInterrupt = nil
				return info
			}(),
			err:    streamErr,
			expect: false,
		},
		{
			name: "already settled does not charge",
			info: func() *relaycommon.RelayInfo {
				info := baseInfo()
				info.Billing = &fakeStreamBillingSettler{settled: true}
				return info
			}(),
			err:    streamErr,
			expect: false,
		},
		{
			name: "non text relay format does not charge",
			info: func() *relaycommon.RelayInfo {
				info := baseInfo()
				info.StreamInterrupt = &relaycommon.StreamInterruptSnapshot{RelayFormat: types.RelayFormatOpenAIAudio}
				return info
			}(),
			err:    streamErr,
			expect: false,
		},
		{
			name:   "violation fee error does not charge",
			info:   baseInfo(),
			err:    violationErr,
			expect: false,
		},
		{
			name:   "nil error does not charge",
			info:   baseInfo(),
			err:    nil,
			expect: false,
		},
	}

	gin.SetMode(gin.TestMode)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expect, shouldChargeStreamInterrupt(tc.info, tc.err))
		})
	}
}

func seedStreamInterruptDailyUsage(t *testing.T, userId, completionTokens int) {
	t.Helper()
	// 清理同进程内残留的样本，保证多次运行结果一致。
	userDailyUsageStore.Delete(userId)
	observeUserDailyUsage(userId, completionTokens, completionTokens)
}

func TestInterruptedStreamQuota(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	const userId = 990003
	seedStreamInterruptDailyUsage(t, userId, 200)

	info := &relaycommon.RelayInfo{
		IsStream:                true,
		RelayFormat:             types.RelayFormatOpenAI,
		FinalRequestRelayFormat: types.RelayFormatOpenAI,
		OriginModelName:         "test-model",
		StartTime:               time.Now(),
		UserId:                  userId,
		PriceData: hosttypes.PriceData{
			ModelRatio:         1,
			CompletionRatio:    2,
			CacheRatio:         0.1,
			CacheCreationRatio: 1.25,
			GroupRatioInfo: hosttypes.GroupRatioInfo{
				GroupRatio: 1,
			},
		},
	}

	quota, billedInputTokens, avgOutputTokens, ok := interruptedStreamQuota(ctx, info, 1000)
	require.True(t, ok)
	// 输入 1000 全额按输入单价计费，不做缓存折扣；输出按当天平均 200 计费。
	require.Equal(t, 1000, billedInputTokens)
	require.Equal(t, 200, avgOutputTokens)
	require.Equal(t, 1400, quota)

	// 当天无样本时平均输出为 0，只按输入 token 计费。
	info.UserId = 990004
	quota, billedInputTokens, avgOutputTokens, ok = interruptedStreamQuota(ctx, info, 1000)
	require.True(t, ok)
	require.Equal(t, 1000, billedInputTokens)
	require.Zero(t, avgOutputTokens)
	require.Equal(t, 1000, quota)
}

func TestInterruptedStreamQuotaUsesFullInputLengthForTiered(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	const userId = 990005
	seedStreamInterruptDailyUsage(t, userId, 0)

	expr := `len <= 200000 ? tier("standard", p * 1.5) : tier("long_context", p * 3)`
	info := &relaycommon.RelayInfo{
		IsStream:                true,
		RelayFormat:             types.RelayFormatOpenAI,
		FinalRequestRelayFormat: types.RelayFormatOpenAI,
		OriginModelName:         "test-model",
		StartTime:               time.Now(),
		UserId:                  userId,
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 2,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:  "tiered_expr",
			ExprString:   expr,
			ExprHash:     billingexpr.ExprHashString(expr),
			GroupRatio:   1,
			QuotaPerUnit: testQuotaPerUnit,
		},
	}

	quota, billedInputTokens, avgOutputTokens, ok := interruptedStreamQuota(ctx, info, 300000)
	require.True(t, ok)
	require.Equal(t, 300000, billedInputTokens)
	require.Zero(t, avgOutputTokens)
	// 全部输入按 long_context 档位计费：300000 * 3 / 1M * 500K = 450000。
	require.Equal(t, 450000, quota)
}

func TestInterruptedStreamQuotaUsePrice(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	info := &relaycommon.RelayInfo{
		IsStream:                true,
		RelayFormat:             types.RelayFormatOpenAI,
		FinalRequestRelayFormat: types.RelayFormatOpenAI,
		OriginModelName:         "test-model",
		StartTime:               time.Now(),
		UserId:                  990006,
		PriceData: hosttypes.PriceData{
			UsePrice:       true,
			ModelPrice:     0.002,
			GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
	}

	quota, billedInputTokens, avgOutputTokens, ok := interruptedStreamQuota(ctx, info, 1000)
	require.True(t, ok)
	require.Equal(t, 1000, billedInputTokens)
	require.Zero(t, avgOutputTokens)
	require.Equal(t, 1000, quota)
}

func setupStreamInterruptBillingDB(t *testing.T) {
	t.Helper()
	previousDB := model.DB
	previousBatch := common.BatchUpdateEnabled
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Channel{}))
	model.DB = db
	common.BatchUpdateEnabled = false
	t.Cleanup(func() {
		model.DB = previousDB
		common.BatchUpdateEnabled = previousBatch
	})
}

func newStreamInterruptBillingRelayInfo(userId int, settler *fakeStreamBillingSettler) *relaycommon.RelayInfo {
	priceData := hosttypes.PriceData{
		ModelRatio:      1,
		CompletionRatio: 2,
		GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1},
	}
	info := &relaycommon.RelayInfo{
		IsStream:                true,
		RelayFormat:             types.RelayFormatOpenAI,
		FinalRequestRelayFormat: types.RelayFormatOpenAI,
		OriginModelName:         "test-model",
		StartTime:               time.Now(),
		UserId:                  userId,
		ChannelMeta:             &relaycommon.ChannelMeta{ChannelId: 1},
		PriceData:               priceData,
		Billing:                 settler,
		StreamInterrupt: &relaycommon.StreamInterruptSnapshot{
			InputTokens: 1000,
			ChannelId:   1,
			RelayFormat: types.RelayFormatOpenAI,
			PriceData:   priceData,
		},
	}
	info.SetEstimatePromptTokens(1000)
	return info
}

func setupStreamInterruptBillingUser(t *testing.T, userId int) {
	t.Helper()
	require.NoError(t, model.DB.Create(&model.User{
		Id:       userId,
		Username: "interrupt-billing-test",
	}).Error)
	require.NoError(t, model.DB.Create(&model.Channel{
		Id:   1,
		Key:  "test-key",
		Name: "interrupt-billing-test",
	}).Error)
}

func TestChargeStreamInterruptBillingIfNeededSettlesOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupStreamInterruptBillingDB(t)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	const userId = 991001
	setupStreamInterruptBillingUser(t, userId)
	seedStreamInterruptDailyUsage(t, userId, 200)

	settler := &fakeStreamBillingSettler{}
	info := newStreamInterruptBillingRelayInfo(userId, settler)

	require.True(t, ChargeStreamInterruptBillingIfNeeded(ctx, info, types.NewError(nil, types.ErrorCodeBadResponseBody)))
	require.Equal(t, 1, settler.settleCalls)
	require.Equal(t, []int{1400}, settler.settleQuotas)
	require.True(t, settler.IsSettled())

	var user model.User
	require.NoError(t, model.DB.First(&user, userId).Error)
	require.Equal(t, 1400, user.UsedQuota)
	require.Equal(t, 1, user.RequestCount)

	var channel model.Channel
	require.NoError(t, model.DB.First(&channel, 1).Error)
	require.Equal(t, int64(1400), channel.UsedQuota)

	// 已结算的会话不能重复计费。
	require.False(t, ChargeStreamInterruptBillingIfNeeded(ctx, info, types.NewError(nil, types.ErrorCodeBadResponseBody)))
	require.Equal(t, 1, settler.settleCalls)
}

func TestChargeStreamInterruptBillingSkipsStatsWhenSettleFailsWithoutCommit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupStreamInterruptBillingDB(t)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	const userId = 991002
	setupStreamInterruptBillingUser(t, userId)
	seedStreamInterruptDailyUsage(t, userId, 200)

	settler := &fakeStreamBillingSettler{settleErr: errors.New("settle failed")}
	info := newStreamInterruptBillingRelayInfo(userId, settler)

	require.False(t, ChargeStreamInterruptBillingIfNeeded(ctx, info, types.NewError(nil, types.ErrorCodeBadResponseBody)))
	require.Equal(t, 1, settler.settleCalls)

	var user model.User
	require.NoError(t, model.DB.First(&user, userId).Error)
	require.Zero(t, user.UsedQuota)
	require.Zero(t, user.RequestCount)
}

func TestChargeStreamInterruptBillingCountsStatsAfterPartialSettleFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupStreamInterruptBillingDB(t)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	const userId = 991003
	setupStreamInterruptBillingUser(t, userId)
	seedStreamInterruptDailyUsage(t, userId, 200)

	settler := &fakeStreamBillingSettler{
		settleErr:            errors.New("token quota adjustment failed"),
		settleErrAfterCommit: true,
	}
	info := newStreamInterruptBillingRelayInfo(userId, settler)

	require.True(t, ChargeStreamInterruptBillingIfNeeded(ctx, info, types.NewError(nil, types.ErrorCodeBadResponseBody)))
	require.Equal(t, 1, settler.settleCalls)

	var user model.User
	require.NoError(t, model.DB.First(&user, userId).Error)
	require.Equal(t, 1400, user.UsedQuota)
	require.Equal(t, 1, user.RequestCount)
}
