package service

import (
	"context"
	"errors"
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

// CountStreamLocalPromptTokens 在请求入口为流式请求计算并记录本地输入 token。
// 客户端中断流时上游不会返回 usage，也就拿不到输入 token；因此中断计费的输入
// 必须来自平台本地 tokenizer 对用户输入的计数。全局关闭 CountToken 时
// EstimateRequestToken 返回 0，这里会基于完整请求 meta 补算一次并写回 RelayInfo，
// 供流中断估算与缺 usage 的本地兜底全额按输入价计费。
func CountStreamLocalPromptTokens(c *gin.Context, request dto.Request, meta *types.TokenCountMeta, relayInfo *relaycommon.RelayInfo, metaIsFull bool) (int, error) {
	if relayInfo == nil || !relayInfo.IsStream {
		return 0, nil
	}
	if existing := relayInfo.GetEstimatePromptTokens(); existing > 0 {
		return existing, nil
	}
	if !metaIsFull || meta == nil || meta.CombineText == "" {
		if request != nil {
			meta = request.GetTokenCountMeta()
		}
	}
	if meta == nil {
		return 0, nil
	}
	counted, err := EstimateChannelCapacityTokens(c, meta, relayInfo)
	if err != nil {
		// 保留原有媒体估算失败的兜底；计数准入失败必须在上游调用前终止。
		if errors.Is(err, common.ErrLongContextTimeout) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, err
		}
		if c != nil {
			logger.LogWarn(c, fmt.Sprintf("failed to count local prompt tokens for stream: %s", err.Error()))
		}
		return 0, nil
	}
	if counted > 0 {
		relayInfo.SetEstimatePromptTokens(counted)
	}
	return counted, nil
}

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
	// InputTokens 取请求入口本地 tokenizer 计算并记录的输入 token（见 CountStreamLocalPromptTokens），
	// 不取上游 usage：客户端中断时上游不会返回 usage/输入 token。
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

// interruptedStreamQuota 估算流中断费用：输入 token 按平台计算值全额按输入单价计费
// （不区分缓存、不做缓存折扣），输出 token 按用户当天平均每请求输出量估算；
// 费用 = token 数 × 单价 × 倍率（由 calculateTextQuotaSummary 按模型倍率、分组倍率与
// 输出倍率计算）。
func interruptedStreamQuota(ctx *gin.Context, relayInfo *relaycommon.RelayInfo, inputTokens int) (quota int, billedInputTokens int, avgOutputTokens int, ok bool) {
	if inputTokens <= 0 {
		return 0, 0, 0, false
	}
	avgOutputTokens = GetUserDailyUsageAverageOutputTokens(relayInfo.UserId)

	// 不填缓存相关字段：全部输入 token 都按输入单价计费，不按缓存折扣。
	usage := &dto.Usage{
		PromptTokens:     inputTokens,
		CompletionTokens: avgOutputTokens,
		TotalTokens:      inputTokens + avgOutputTokens,
	}
	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)
	if snap := relayInfo.TieredBillingSnapshot; snap != nil {
		usedVars := billingexpr.UsedVars(snap.ExprString)
		params := BuildTieredTokenParams(usage, summary.IsClaudeUsageSemantic, usedVars)
		// 档位按完整输入上下文长度判定。
		params.Len = float64(inputTokens)
		if tieredOk, tieredQuota, tieredRes := TryTieredSettle(relayInfo, params); tieredOk {
			summary.Quota = composeTieredTextQuota(relayInfo, summary, tieredQuota, tieredRes)
		}
	}
	// 需求公式只含输入与平均输出两项，工具调用附加费不计入中断估算。
	summary.Quota -= common.QuotaFromDecimal(summary.ToolCallSurchargeQuota)
	if summary.Quota < 0 {
		summary.Quota = 0
	}
	if summary.Quota <= 0 {
		return 0, 0, 0, false
	}
	return summary.Quota, inputTokens, avgOutputTokens, true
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

	quota, billedInputTokens, avgOutputTokens, ok := interruptedStreamQuota(ctx, &billingInfo, snap.InputTokens)
	if !ok {
		return false
	}
	logger.LogInfo(ctx, fmt.Sprintf("interrupted stream billed from local input tokens (userId=%d, requestId=%s, inputTokens=%d, avgOutputTokens=%d, quota=%d)",
		relayInfo.UserId, relayInfo.RequestId, billedInputTokens, avgOutputTokens, quota))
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
