package claude

import (
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"

	"github.com/gin-gonic/gin"
)

func stopReasonClaude2OpenAI(reason string) string {
	return relayconvert.StopReasonClaudeToOpenAI(reason)
}

func maybeMarkClaudeRefusal(c *gin.Context, stopReason string) {
	if c == nil {
		return
	}
	if strings.EqualFold(stopReason, "refusal") {
		common.SetContextKey(c, constant.ContextKeyAdminRejectReason, "claude_stop_reason=refusal")
	}
}

func StreamResponseClaude2OpenAI(claudeResponse *dto.ClaudeResponse) *dto.ChatCompletionsStreamResponse {
	return relayconvert.StreamResponseClaude2OpenAI(claudeResponse)
}

func ResponseClaude2OpenAI(claudeResponse *dto.ClaudeResponse) *dto.OpenAITextResponse {
	return relayconvert.ResponseClaude2OpenAI(claudeResponse)
}

type ClaudeResponseInfo = relayconvert.ClaudeResponseInfo

func cacheCreationTokensForOpenAIUsage(usage *dto.Usage) int {
	if usage == nil {
		return 0
	}
	openAIUsage := relayconvert.UsageFromClaudeUsage(usage)
	if openAIUsage == nil {
		return 0
	}
	return openAIUsage.PromptTokens - usage.PromptTokens - usage.PromptTokensDetails.CachedTokens
}

func buildOpenAIStyleUsageFromClaudeUsage(usage *dto.Usage) dto.Usage {
	mapped := relayconvert.UsageFromClaudeUsage(usage)
	if mapped == nil {
		return dto.Usage{}
	}
	return *mapped
}

func buildMessageDeltaPatchUsage(claudeResponse *dto.ClaudeResponse, claudeInfo *ClaudeResponseInfo) *dto.ClaudeUsage {
	return relayconvert.BuildMessageDeltaPatchUsage(claudeResponse, claudeInfo)
}

// planFromClaudeUsage 从原生 ClaudeUsage 计算（或幂等复用）模拟缓存规划。
// billingInput 为 anthropic 语义的上游输入总量 = input + read + creation。
func planFromClaudeUsage(info *relaycommon.RelayInfo, usage *dto.ClaudeUsage) *service.SimulatedCachePlan {
	if info == nil || usage == nil {
		return nil
	}
	real5m := usage.GetCacheCreation5mTokens()
	real1h := usage.GetCacheCreation1hTokens()
	realCreationTotal := usage.CacheCreationInputTokens
	if realCreationTotal == 0 {
		realCreationTotal = real5m + real1h
	}
	billingInput := usage.InputTokens + usage.CacheReadInputTokens + usage.CacheCreationInputTokens
	return service.PlanSimulatedCacheCreation(info, billingInput, usage.CacheReadInputTokens, realCreationTotal, real5m, real1h)
}

// reapplySimulatedCachePlanToStream 在 message_delta 等后续事件上重新用本地
// plan 覆盖 usage：FormatClaudeResponseInfo 会先用上游 message_delta 的 5m
// 创建值更新 claudeInfo，如果不恢复，计费侧是 1h、响应侧却会退回 5m。
func reapplySimulatedCachePlanToStream(info *relaycommon.RelayInfo, claudeResponse *dto.ClaudeResponse, claudeInfo *ClaudeResponseInfo) {
	if info == nil || info.SimulatedCachePlan == nil {
		return
	}
	if claudeInfo != nil && claudeInfo.Usage != nil {
		service.ApplyPlanToUsage(info.SimulatedCachePlan, claudeInfo.Usage)
	}
	if claudeResponse != nil && claudeResponse.Type == "message_delta" && claudeResponse.Usage != nil {
		injectedUsage := *claudeResponse.Usage
		service.ApplyPlanToClaudeUsage(info.SimulatedCachePlan, &injectedUsage)
		claudeResponse.Usage = &injectedUsage
	}
}

func shouldSkipClaudeMessageDeltaUsagePatch(info *relaycommon.RelayInfo) bool {
	if model_setting.GetGlobalSettings().PassThroughRequestEnabled {
		return true
	}
	if info == nil {
		return false
	}
	return info.ChannelSetting.PassThroughBodyEnabled
}

// applyUpstreamMshCacheToClaudeStream 把上游 Msh 分档头同步到 Claude 流式
// 事件的嵌套/顶层 usage。模拟缓存 plan 存在时函数内部会自动跳过。
func applyUpstreamMshCacheToClaudeStream(info *relaycommon.RelayInfo, claudeResponse *dto.ClaudeResponse, claudeInfo *ClaudeResponseInfo) bool {
	if claudeInfo == nil || claudeInfo.Usage == nil {
		return false
	}
	applied := service.ApplyUpstreamMshCacheUsage(info, claudeInfo.Usage)
	if claudeResponse != nil {
		if claudeResponse.Usage != nil {
			service.ApplyUpstreamMshCacheToClaudeUsage(info, claudeResponse.Usage)
		}
		if claudeResponse.Message != nil && claudeResponse.Message.Usage != nil {
			service.ApplyUpstreamMshCacheToClaudeUsage(info, claudeResponse.Message.Usage)
		}
	}
	return applied
}

func patchClaudeMessageDeltaUsageData(data string, usage *dto.ClaudeUsage) string {
	return relayconvert.PatchClaudeMessageDeltaUsageData(data, usage)
}

func FormatClaudeResponseInfo(claudeResponse *dto.ClaudeResponse, oaiResponse *dto.ChatCompletionsStreamResponse, claudeInfo *ClaudeResponseInfo) bool {
	return relayconvert.FormatClaudeResponseInfo(claudeResponse, oaiResponse, claudeInfo)
}

func HandleStreamResponseData(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo, data string) *types.NewAPIError {
	var claudeResponse dto.ClaudeResponse
	err := common.UnmarshalJsonStr(data, &claudeResponse)
	if err != nil {
		common.SysLog("error unmarshalling stream response: " + err.Error())
		return types.NewError(err, types.ErrorCodeBadResponseBody)
	}
	if claudeError := claudeResponse.GetClaudeError(); claudeError != nil && claudeError.Type != "" {
		return types.WithClaudeError(*claudeError, http.StatusInternalServerError)
	}
	if claudeResponse.StopReason != "" {
		maybeMarkClaudeRefusal(c, claudeResponse.StopReason)
	}
	if claudeResponse.Delta != nil && claudeResponse.Delta.StopReason != nil {
		maybeMarkClaudeRefusal(c, *claudeResponse.Delta.StopReason)
	}
	if info.RelayFormat == types.RelayFormatClaude {
		FormatClaudeResponseInfo(&claudeResponse, nil, claudeInfo)

		if claudeResponse.Type == "message_start" {
			// message_start, 获取usage
			if claudeResponse.Message != nil {
				info.UpstreamModelName = claudeResponse.Message.Model
			}
			// 上游 Msh 分档头先落到 message_start usage；模拟缓存开启时该调用跳过，
			// 下面的 plan 仍是创建量的唯一口径。
			mshApplied := applyUpstreamMshCacheToClaudeStream(info, &claudeResponse, claudeInfo)
			// 规划模拟缓存创建：替换事件内 message.usage，并同步 claudeInfo.Usage，
			// 保证后续 message_delta 的 patch 不会把注入的 cache 字段归零。
			if claudeResponse.Message != nil && claudeResponse.Message.Usage != nil {
				if plan := planFromClaudeUsage(info, claudeResponse.Message.Usage); plan != nil {
					injectedUsage := *claudeResponse.Message.Usage
					service.ApplyPlanToClaudeUsage(plan, &injectedUsage)
					service.ApplyPlanToUsage(plan, claudeInfo.Usage)
					if rewritten, err := relaycommon.ReplaceClaudeMessageStartUsageRawJSON(data, &injectedUsage); err == nil {
						data = rewritten
					}
					claudeResponse.Message.Usage = &injectedUsage
				} else if mshApplied {
					if rewritten, err := relaycommon.ReplaceClaudeMessageStartUsageRawJSON(data, claudeResponse.Message.Usage); err == nil {
						data = rewritten
					}
				}
			}
		} else if claudeResponse.Type == "message_delta" {
			// 确保 message_delta 的 usage 包含完整的 input_tokens 和 cache 相关字段
			// 解决 AWS Bedrock 等上游返回的 message_delta 缺少这些字段的问题
			applyUpstreamMshCacheToClaudeStream(info, &claudeResponse, claudeInfo)
			reapplySimulatedCachePlanToStream(info, &claudeResponse, claudeInfo)
			if !shouldSkipClaudeMessageDeltaUsagePatch(info) {
				data = patchClaudeMessageDeltaUsageData(data, buildMessageDeltaPatchUsage(&claudeResponse, claudeInfo))
			}
		}
		countClaudeStreamBillableTools(c, info, &claudeResponse)
		helper.ClaudeChunkData(c, claudeResponse, data)
	} else if info.RelayFormat == types.RelayFormatOpenAI {
		response := StreamResponseClaude2OpenAI(&claudeResponse)

		if !FormatClaudeResponseInfo(&claudeResponse, response, claudeInfo) {
			return nil
		}
		// 上游 Msh 分档头先落到 claudeInfo；模拟缓存开启时该调用跳过。
		service.ApplyUpstreamMshCacheUsage(info, claudeInfo.Usage)

		// message_start 拿到上游 usage 后规划；注入 claudeInfo.Usage，流式末帧
		// （HandleStreamFinalResponse 补发）与结算都从同一份 plan 读数。
		if claudeResponse.Type == "message_start" && claudeResponse.Message != nil && claudeResponse.Message.Usage != nil {
			if plan := planFromClaudeUsage(info, claudeResponse.Message.Usage); plan != nil {
				service.ApplyPlanToUsage(plan, claudeInfo.Usage)
			}
		}
		// message_delta 的 FormatClaudeResponseInfo 可能把上游 5m 创建量写回
		// claudeInfo；最终 OpenAI usage 必须继续以本地 plan 的 1h/5m 拆分为准。
		reapplySimulatedCachePlanToStream(info, &claudeResponse, claudeInfo)

		countClaudeStreamBillableTools(c, info, &claudeResponse)

		err = helper.ObjectData(c, response)
		if err != nil {
			logger.LogError(c, "send_stream_response_failed: "+err.Error())
		}
	}
	return nil
}

func countClaudeStreamBillableTools(c *gin.Context, info *relaycommon.RelayInfo, claudeResponse *dto.ClaudeResponse) {
	if claudeResponse == nil {
		return
	}
	if claudeResponse.Type == "content_block_start" &&
		claudeResponse.ContentBlock != nil &&
		claudeResponse.ContentBlock.Type == "tool_use" {
		info.CountBillableToolCall(dto.BuildInCallToolUse, claudeResponse.ContentBlock.Name)
	}
	if claudeResponse.Type == "message_delta" &&
		claudeResponse.Usage != nil &&
		claudeResponse.Usage.ServerToolUse != nil &&
		claudeResponse.Usage.ServerToolUse.WebSearchRequests > 0 {
		c.Set("claude_web_search_requests", claudeResponse.Usage.ServerToolUse.WebSearchRequests)
	}
}

func HandleStreamFinalResponse(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo) {
	if claudeInfo.Usage.PromptTokens == 0 {
		//上游出错
	}
	if claudeInfo.Usage.CompletionTokens == 0 || !claudeInfo.Done {
		if common.DebugEnabled {
			common.SysLog("claude response usage is not complete, maybe upstream error")
		}
		// 只补缺失字段，不整份覆盖——保留 message_start 已拿到的 cache 字段
		fallback := service.ResponseText2Usage(c, claudeInfo.ResponseText.String(), info.UpstreamModelName, info.GetEstimatePromptTokens())
		if claudeInfo.Usage.CompletionTokens == 0 ||
			(!claudeInfo.Done && fallback.CompletionTokens > claudeInfo.Usage.CompletionTokens) {
			claudeInfo.Usage.CompletionTokens = fallback.CompletionTokens
		}
		if claudeInfo.Usage.PromptTokens == 0 {
			claudeInfo.Usage.PromptTokens = fallback.PromptTokens
		}
		claudeInfo.Usage.TotalTokens = claudeInfo.Usage.PromptTokens + claudeInfo.Usage.CompletionTokens
	}
	if claudeInfo.Usage != nil {
		claudeInfo.Usage.UsageSemantic = "anthropic"
	}
	if claudeInfo.Usage != nil && claudeInfo.Usage.BillingUsage == nil {
		claudeInfo.Usage.BillingUsage = dto.NewClaudeMessagesBillingUsage(buildMessageDeltaPatchUsage(nil, claudeInfo))
	}

	if info.RelayFormat == types.RelayFormatClaude {
		//
	} else if info.RelayFormat == types.RelayFormatOpenAI {
		if info.ShouldIncludeUsage {
			openAIUsage := buildOpenAIStyleUsageFromClaudeUsage(claudeInfo.Usage)
			response := helper.GenerateFinalUsageResponse(claudeInfo.ResponseId, claudeInfo.Created, info.UpstreamModelName, openAIUsage)
			err := helper.ObjectData(c, response)
			if err != nil {
				common.SysLog("send final response failed: " + err.Error())
			}
		}
		helper.Done(c)
	}
}

func ClaudeStreamHandler(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (*dto.Usage, *types.NewAPIError) {
	claudeInfo := &ClaudeResponseInfo{
		ResponseId:   helper.GetResponseID(c),
		Created:      common.GetTimestamp(),
		Model:        info.UpstreamModelName,
		ResponseText: strings.Builder{},
		Usage:        &dto.Usage{},
	}
	var output service.ConnectionOutputCounter
	var err *types.NewAPIError
	scannerErr := helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {
		err = HandleStreamResponseData(c, info, claudeInfo, data)
		if err != nil {
			sr.Stop(err)
			return
		}
		output.Update(info.RequestId, claudeInfo.ResponseText.String(), info.UpstreamModelName, 0)
	})
	if err != nil {
		return nil, err
	}
	if scannerErr != nil {
		return nil, scannerErr
	}

	HandleStreamFinalResponse(c, info, claudeInfo)
	return claudeInfo.Usage, nil
}

func HandleClaudeResponseData(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo, httpResp *http.Response, data []byte) *types.NewAPIError {
	var claudeResponse dto.ClaudeResponse
	err := common.Unmarshal(data, &claudeResponse)
	if err != nil {
		return types.NewError(err, types.ErrorCodeBadResponseBody)
	}
	if claudeError := claudeResponse.GetClaudeError(); claudeError != nil && claudeError.Type != "" {
		return types.WithClaudeError(*claudeError, http.StatusInternalServerError)
	}
	maybeMarkClaudeRefusal(c, claudeResponse.StopReason)
	if claudeInfo.Usage == nil {
		claudeInfo.Usage = &dto.Usage{}
	}
	var plan *service.SimulatedCachePlan
	var mshApplied bool
	if claudeResponse.Usage != nil {
		claudeInfo.Usage.PromptTokens = claudeResponse.Usage.InputTokens
		claudeInfo.Usage.CompletionTokens = claudeResponse.Usage.OutputTokens
		claudeInfo.Usage.TotalTokens = claudeResponse.Usage.InputTokens + claudeResponse.Usage.OutputTokens
		claudeInfo.Usage.UsageSemantic = "anthropic"
		claudeInfo.Usage.BillingUsage = dto.NewClaudeMessagesBillingUsage(claudeResponse.Usage)
		claudeInfo.Usage.PromptTokensDetails.CachedTokens = claudeResponse.Usage.CacheReadInputTokens
		claudeInfo.Usage.PromptTokensDetails.CachedCreationTokens = claudeResponse.Usage.CacheCreationInputTokens
		claudeInfo.Usage.ClaudeCacheCreation5mTokens = claudeResponse.Usage.GetCacheCreation5mTokens()
		claudeInfo.Usage.ClaudeCacheCreation1hTokens = claudeResponse.Usage.GetCacheCreation1hTokens()
		// 上游 Msh 分档头优先于 body 的聚合创建量；模拟缓存开启时该调用自动跳过。
		mshApplied = service.ApplyUpstreamMshCacheUsage(info, claudeInfo.Usage)
		if mshApplied {
			service.ApplyUpstreamMshCacheToClaudeUsage(info, claudeResponse.Usage)
		}
		// 规划模拟缓存创建并注入 claudeInfo.Usage（anthropic 语义），Chat 侧 builder
		// 与结算都从这份 plan 读数；规划不生效时保持上游原值不变。
		plan = planFromClaudeUsage(info, claudeResponse.Usage)
		if plan != nil {
			service.ApplyPlanToUsage(plan, claudeInfo.Usage)
		}
	}
	var responseData []byte
	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		openaiResponse := ResponseClaude2OpenAI(&claudeResponse)
		openaiResponse.Usage = buildOpenAIStyleUsageFromClaudeUsage(claudeInfo.Usage)
		responseData, err = common.Marshal(openaiResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
	case types.RelayFormatClaude:
		if plan != nil {
			injectedUsage := *claudeResponse.Usage
			service.ApplyPlanToClaudeUsage(plan, &injectedUsage)
			if rewritten, rewriteErr := relaycommon.ReplaceTopLevelUsageRawJSON(data, &injectedUsage); rewriteErr == nil {
				responseData = rewritten
			} else {
				responseData = data
			}
		} else if mshApplied && claudeResponse.Usage != nil {
			if rewritten, rewriteErr := relaycommon.ReplaceTopLevelUsageRawJSON(data, claudeResponse.Usage); rewriteErr == nil {
				responseData = rewritten
			} else {
				responseData = data
			}
		} else {
			responseData = data
		}
	}

	if claudeResponse.Usage != nil && claudeResponse.Usage.ServerToolUse != nil && claudeResponse.Usage.ServerToolUse.WebSearchRequests > 0 {
		c.Set("claude_web_search_requests", claudeResponse.Usage.ServerToolUse.WebSearchRequests)
	}

	for _, block := range claudeResponse.Content {
		if block.Type == "tool_use" {
			info.CountBillableToolCall(dto.BuildInCallToolUse, block.Name)
		}
	}

	service.IOCopyBytesGracefully(c, httpResp, responseData)
	return nil
}

func ClaudeHandler(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	claudeInfo := &ClaudeResponseInfo{
		ResponseId:   helper.GetResponseID(c),
		Created:      common.GetTimestamp(),
		Model:        info.UpstreamModelName,
		ResponseText: strings.Builder{},
		Usage:        &dto.Usage{},
	}
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
	}
	logger.LogDebug(c, "responseBody: %s", responseBody)
	handleErr := HandleClaudeResponseData(c, info, claudeInfo, resp, responseBody)
	if handleErr != nil {
		return nil, handleErr
	}
	return claudeInfo.Usage, nil
}
