package service

import (
	"fmt"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"

	"github.com/gin-gonic/gin"
)

// CaptureStreamInterruptForBilling 记录本次 attempt 的流中断快照。
// 只有确实产出过可见内容/推理内容才算“中断”，零输出失败仍走退款。
func CaptureStreamInterruptForBilling(relayInfo *relaycommon.RelayInfo) {
	if relayInfo == nil || !relayInfo.IsStream {
		return
	}
	status := relayInfo.StreamStatus
	if status == nil || (!status.HasContentDelta() && !status.HasReasoningDelta()) {
		return
	}
	snapshot := &relaycommon.StreamInterruptSnapshot{
		InputTokens:              relayInfo.GetEstimatePromptTokens(),
		ChannelTPMReservedTokens: relayInfo.ChannelTPMReservedTokens,
		RelayFormat:              relayInfo.GetFinalRequestRelayFormat(),
		PriceData:                relayInfo.PriceData,
		TieredBillingSnapshot:    relayInfo.TieredBillingSnapshot,
	}
	// ChannelMeta 由 handler 初始化；未初始化时渠道信息未知，留空即可。
	if relayInfo.ChannelMeta != nil {
		snapshot.ChannelId = relayInfo.ChannelId
	}
	relayInfo.StreamInterrupt = snapshot
}

// shouldChargeStreamInterrupt 判断流式请求是否应按流中断计费：
// 已记录产出过内容的流式尝试、会话尚未结算、且不是违规费用类错误。
func shouldChargeStreamInterrupt(relayInfo *relaycommon.RelayInfo, apiErr *types.NewAPIError) bool {
	if relayInfo == nil || apiErr == nil {
		return false
	}
	if !relayInfo.IsStream {
		return false
	}
	if relayInfo.Billing == nil || relayInfo.Billing.IsSettled() {
		return false
	}
	snap := relayInfo.StreamInterrupt
	if snap == nil {
		return false
	}
	switch snap.RelayFormat {
	case types.RelayFormatOpenAI,
		types.RelayFormatClaude,
		types.RelayFormatGemini,
		types.RelayFormatOpenAIResponses,
		types.RelayFormatOpenAIResponsesCompaction:
	default:
		return false
	}
	return !IsViolationFeeCode(apiErr.GetErrorCode())
}

// interruptedStreamQuota 用当天平均缓存率与平均输出 token 估算流中断费用。
// 缓存部分完全不计费，只按真实输入 token 与估算输出 token 计价。
func interruptedStreamQuota(ctx *gin.Context, relayInfo *relaycommon.RelayInfo, inputTokens int) (quota int, realInputTokens int, avgOutputTokens int, ok bool) {
	if inputTokens <= 0 {
		return 0, 0, 0, false
	}
	cacheRate, avgOutputTokens := GetUserDailyUsageAverages(relayInfo.UserId)
	cachedTokens := common.QuotaRound(float64(inputTokens) * cacheRate)
	if cachedTokens < 0 {
		cachedTokens = 0
	} else if cachedTokens > inputTokens {
		cachedTokens = inputTokens
	}
	realInputTokens = inputTokens - cachedTokens
	if realInputTokens <= 0 && avgOutputTokens <= 0 {
		return 0, 0, 0, false
	}

	// CachedTokens 保持 0：缓存部分不计费，而不是按 CacheRatio 打折。
	usage := &dto.Usage{
		PromptTokens:     realInputTokens,
		CompletionTokens: avgOutputTokens,
		TotalTokens:      realInputTokens + avgOutputTokens,
	}
	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)
	if snap := relayInfo.TieredBillingSnapshot; snap != nil {
		usedVars := billingexpr.UsedVars(snap.ExprString)
		params := BuildTieredTokenParams(usage, summary.IsClaudeUsageSemantic, usedVars)
		// 档位按完整输入上下文长度判定（含缓存部分），不能只用扣缓存后的真实输入。
		params.Len = float64(inputTokens)
		if tieredOk, tieredQuota, tieredRes := TryTieredSettle(relayInfo, params); tieredOk {
			summary.Quota = composeTieredTextQuota(relayInfo, summary, tieredQuota, tieredRes)
		}
	}
	// 需求公式只含真实输入与平均输出两项，工具调用附加费不计入中断估算。
	summary.Quota -= common.QuotaFromDecimal(summary.ToolCallSurchargeQuota)
	if summary.Quota < 0 {
		summary.Quota = 0
	}
	if summary.Quota <= 0 {
		return 0, 0, 0, false
	}
	return summary.Quota, realInputTokens, avgOutputTokens, true
}

// ChargeStreamInterruptBillingIfNeeded 在流式请求中断时按估算用量直接结算扣费。
// 不写消费日志；结算成功后返回 true，调用方不应再退款。
func ChargeStreamInterruptBillingIfNeeded(ctx *gin.Context, relayInfo *relaycommon.RelayInfo, apiErr *types.NewAPIError) bool {
	if !shouldChargeStreamInterrupt(relayInfo, apiErr) {
		return false
	}
	snap := relayInfo.StreamInterrupt

	// 用该次尝试的快照计费，避免重试后的价格、渠道等覆盖中断发生的尝试。
	billingInfo := *relayInfo
	// ChannelMeta 是指针，必须复制一份再覆盖 ChannelId，避免污染原 RelayInfo 的渠道信息。
	channelMeta := relaycommon.ChannelMeta{}
	if relayInfo.ChannelMeta != nil {
		channelMeta = *relayInfo.ChannelMeta
	}
	billingInfo.ChannelMeta = &channelMeta
	billingInfo.PriceData = snap.PriceData
	billingInfo.TieredBillingSnapshot = snap.TieredBillingSnapshot
	billingInfo.ChannelId = snap.ChannelId
	billingInfo.ChannelTPMReservedTokens = snap.ChannelTPMReservedTokens
	billingInfo.FinalRequestRelayFormat = snap.RelayFormat

	quota, _, avgOutputTokens, ok := interruptedStreamQuota(ctx, &billingInfo, snap.InputTokens)
	if !ok {
		return false
	}
	if clamp := billingInfo.QuotaClamp; clamp != nil {
		relayInfo.QuotaClamp = clamp
		logger.LogWarn(ctx, fmt.Sprintf("quota saturated while estimating interrupted stream billing (requestId=%s, clamp=%s)", relayInfo.RequestId, clamp.Error()))
	}

	if err := SettleBilling(ctx, &billingInfo, quota); err != nil {
		logger.LogError(ctx, fmt.Sprintf("error settling interrupted stream billing (userId=%d, requestId=%s): %s", relayInfo.UserId, relayInfo.RequestId, err.Error()))
		// 资金来源或令牌调整已提交时继续记账；完全未结算则交给调用方退款。
		if !relayInfo.Billing.IsSettled() {
			return false
		}
	}

	model.UpdateUserUsedQuotaAndRequestCount(relayInfo.UserId, quota)
	model.UpdateChannelUsedQuota(snap.ChannelId, quota)
	settleChannelTPMUsage(ctx, &billingInfo, snap.InputTokens, avgOutputTokens)
	return true
}
