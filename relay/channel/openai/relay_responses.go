package openai

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
)

func OaiResponsesHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	// read response body
	var responsesResponse dto.OpenAIResponsesResponse
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeReadResponseBodyFailed, http.StatusInternalServerError)
	}
	err = common.Unmarshal(responseBody, &responsesResponse)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	if oaiError := responsesResponse.GetOpenAIError(); oaiError != nil && oaiError.Type != "" {
		return nil, types.WithOpenAIError(*oaiError, resp.StatusCode)
	}

	// compute usage
	usage := dto.Usage{}
	if responsesResponse.Usage != nil {
		usage.PromptTokens = responsesResponse.Usage.InputTokens
		usage.CompletionTokens = responsesResponse.Usage.OutputTokens
		usage.TotalTokens = responsesResponse.Usage.TotalTokens
		if responsesResponse.Usage.InputTokensDetails != nil {
			usage.PromptTokensDetails.CachedTokens = responsesResponse.Usage.InputTokensDetails.CachedTokens
			usage.PromptTokensDetails.CachedCreationTokens = responsesResponse.Usage.InputTokensDetails.CachedCreationTokens
			usage.PromptTokensDetails.CacheWriteTokens = responsesResponse.Usage.InputTokensDetails.CacheWriteTokens
			usage.PromptTokensDetails.TextTokens = responsesResponse.Usage.InputTokensDetails.TextTokens
			usage.PromptTokensDetails.AudioTokens = responsesResponse.Usage.InputTokensDetails.AudioTokens
			usage.PromptTokensDetails.ImageTokens = responsesResponse.Usage.InputTokensDetails.ImageTokens
		}
		usage.ClaudeCacheCreation5mTokens = responsesResponse.Usage.ClaudeCacheCreation5mTokens
		usage.ClaudeCacheCreation1hTokens = responsesResponse.Usage.ClaudeCacheCreation1hTokens
	}
	// Count actual tool invocations from Output (not tool declarations).
	for _, output := range responsesResponse.Output {
		switch output.Type {
		case dto.BuildInCallWebSearchCall:
			info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
		case dto.BuildInCallFileSearchCall:
			info.CountBillableToolCall(dto.BuildInCallFileSearchCall, "")
		case dto.BuildInCallFunctionCall:
			info.CountBillableToolCall(dto.BuildInCallFunctionCall, output.Name)
		}
	}

	imageCounter := &relaycommon.ImageGenerationCallCounter{}
	if !relaycommon.IsNonBillableResponsesStatus(responsesResponse.Status) {
		for i := range responsesResponse.Output {
			idx := i
			imageCounter.Observe(&responsesResponse.Output[i], &idx)
		}
	}
	imageCounter.Commit(info)

	// 上游 Msh 分档头优先于 body 的聚合创建量；模拟缓存开启时该调用自动跳过。
	mshApplied := service.ApplyUpstreamMshCacheUsage(info, &usage)
	// 规划模拟缓存创建（Responses 语义）。plan 与响应 usage、结算侧同源；
	// 未生效时保留上游响应字节不变。
	if service.ValidUsage(&usage) {
		plan := service.PlanSimulatedCacheCreation(info,
			usage.PromptTokens,
			usage.PromptTokensDetails.CachedTokens,
			usage.PromptTokensDetails.CacheCreationTokensTotal(),
			usage.ClaudeCacheCreation5mTokens,
			usage.ClaudeCacheCreation1hTokens)
		if plan != nil {
			service.ApplyPlanToResponsesUsage(plan, &usage)
			if rewritten, rewriteErr := relaycommon.ReplaceResponsesUsageRawJSON(responseBody, &usage); rewriteErr == nil {
				responseBody = rewritten
			} else {
				logger.LogError(c, "rewrite responses usage failed: "+rewriteErr.Error())
			}
		} else if mshApplied {
			if rewritten, rewriteErr := relaycommon.ReplaceResponsesUsageRawJSON(responseBody, &usage); rewriteErr == nil {
				responseBody = rewritten
			} else {
				logger.LogError(c, "rewrite responses usage failed: "+rewriteErr.Error())
			}
		}
	}

	// 写入响应体必须在 usage 改写之后，保证客户端看到模拟缓存字段。
	service.IOCopyBytesGracefully(c, resp, responseBody)

	return &usage, nil
}

func OaiResponsesStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	if resp == nil || resp.Body == nil {
		logger.LogError(c, "invalid response or response body")
		return nil, types.NewError(fmt.Errorf("invalid response"), types.ErrorCodeBadResponse)
	}

	defer service.CloseResponseBodyGracefully(resp)

	var usage = &dto.Usage{}
	var responseTextBuilder strings.Builder
	var output service.ConnectionOutputCounter
	imageCounter := &relaycommon.ImageGenerationCallCounter{}
	imageCommitted := false
	var terminalEventType string
	var terminalEventData string
	var terminalHasUsage, mshApplied bool

	scannerErr := helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {

		// 检查当前数据是否包含 completed 状态和 usage 信息
		var streamResponse dto.ResponsesStreamResponse
		if err := common.UnmarshalJsonStr(data, &streamResponse); err != nil {
			logger.LogError(c, "failed to unmarshal stream response: "+err.Error())
			sr.Error(err)
			return
		}
		switch streamResponse.Type {
		case "response.completed", "response.done":
			if streamResponse.Response != nil {
				if streamResponse.Response.Usage != nil {
					if streamResponse.Response.Usage.InputTokens != 0 {
						usage.PromptTokens = streamResponse.Response.Usage.InputTokens
					}
					if streamResponse.Response.Usage.OutputTokens != 0 {
						usage.CompletionTokens = streamResponse.Response.Usage.OutputTokens
					}
					if streamResponse.Response.Usage.TotalTokens != 0 {
						usage.TotalTokens = streamResponse.Response.Usage.TotalTokens
					}
					if streamResponse.Response.Usage.InputTokensDetails != nil {
						usage.PromptTokensDetails.CachedTokens = streamResponse.Response.Usage.InputTokensDetails.CachedTokens
						usage.PromptTokensDetails.CachedCreationTokens = streamResponse.Response.Usage.InputTokensDetails.CachedCreationTokens
						usage.PromptTokensDetails.CacheWriteTokens = streamResponse.Response.Usage.InputTokensDetails.CacheWriteTokens
						usage.PromptTokensDetails.TextTokens = streamResponse.Response.Usage.InputTokensDetails.TextTokens
						usage.PromptTokensDetails.AudioTokens = streamResponse.Response.Usage.InputTokensDetails.AudioTokens
						usage.PromptTokensDetails.ImageTokens = streamResponse.Response.Usage.InputTokensDetails.ImageTokens
					}
					usage.ClaudeCacheCreation5mTokens = streamResponse.Response.Usage.ClaudeCacheCreation5mTokens
					usage.ClaudeCacheCreation1hTokens = streamResponse.Response.Usage.ClaudeCacheCreation1hTokens
					// 上游 Msh 分档头优先于 completed 事件里的聚合创建量。
					mshApplied = service.ApplyUpstreamMshCacheUsage(info, usage)
				}
				if !imageCommitted {
					if relaycommon.IsNonBillableResponsesStatus(streamResponse.Response.Status) {
						imageCounter.Reset()
						imageCounter.Commit(info)
						imageCommitted = true
					} else {
						for i := range streamResponse.Response.Output {
							idx := i
							imageCounter.Observe(&streamResponse.Response.Output[i], &idx)
						}
						imageCounter.Commit(info)
						imageCommitted = true
					}
				}
			} else if !imageCommitted {
				imageCounter.Commit(info)
				imageCommitted = true
			}
		case "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
			if !imageCommitted {
				imageCounter.Reset()
				imageCounter.Commit(info)
				imageCommitted = true
			}
		case "response.output_text.delta":
			// 处理输出文本
			responseTextBuilder.WriteString(streamResponse.Delta)
		case dto.ResponsesOutputTypeItemDone:
			if streamResponse.Item != nil {
				switch streamResponse.Item.Type {
				case dto.BuildInCallWebSearchCall:
					info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
				case dto.BuildInCallFileSearchCall:
					info.CountBillableToolCall(dto.BuildInCallFileSearchCall, "")
				case dto.BuildInCallFunctionCall:
					info.CountBillableToolCall(dto.BuildInCallFunctionCall, streamResponse.Item.Name)
				case dto.ResponsesOutputTypeImageGenerationCall:
					if !imageCommitted {
						imageCounter.Observe(streamResponse.Item, streamResponse.OutputIndex)
					}
				}
			}
		}
		if streamResponse.Type == "response.completed" || streamResponse.Type == "response.done" {
			// Hold the terminal event until the scanner confirms the upstream
			// produced content. Forwarding it earlier would tell the client the
			// response succeeded before the empty-stream check runs.
			terminalEventType = streamResponse.Type
			terminalEventData = data
			terminalHasUsage = streamResponse.Response != nil && streamResponse.Response.Usage != nil
		} else {
			sendResponsesStreamData(c, streamResponse, data)
		}
		output.Update(info.RequestId, responseTextBuilder.String(), info.UpstreamModelName, 0)

	})

	if scannerErr != nil {
		// Do not estimate a zero/partial usage for an empty upstream stream.
		// The scanner has already failed this attempt (SSE error when the
		// response was committed, 502/504 when it was not).
		return nil, scannerErr
	}

	if terminalEventType != "" {
		if service.ValidUsage(usage) {
			// 结算计数可能排队，避免 scanner 的旧写期限在等待期间重置 HTTP/2 流。
			_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{})
			plan := service.PlanSimulatedCacheCreation(info,
				usage.PromptTokens,
				usage.PromptTokensDetails.CachedTokens,
				usage.PromptTokensDetails.CacheCreationTokensTotal(),
				usage.ClaudeCacheCreation5mTokens,
				usage.ClaudeCacheCreation1hTokens)
			if plan != nil {
				service.ApplyPlanToResponsesUsage(plan, usage)
			}
			if terminalHasUsage && (plan != nil || mshApplied) {
				if rewritten, rewriteErr := relaycommon.ReplaceResponsesEventUsageRawJSON(terminalEventData, usage); rewriteErr == nil {
					terminalEventData = rewritten
				} else {
					logger.LogError(c, "rewrite responses stream usage failed: "+rewriteErr.Error())
				}
			}
		}
		helper.ExtendWriteDeadline(c)
		sendResponsesStreamData(c, dto.ResponsesStreamResponse{Type: terminalEventType}, terminalEventData)
	}

	if usage.CompletionTokens == 0 {
		// 计算输出文本的 token 数量
		tempStr := responseTextBuilder.String()
		if len(tempStr) > 0 {
			// 非正常结束，使用输出文本的 token 数量
			completionTokens := service.CountTextToken(tempStr, info.UpstreamModelName)
			usage.CompletionTokens = completionTokens
		}
	}

	if usage.PromptTokens == 0 && usage.CompletionTokens != 0 {
		usage.PromptTokens = info.GetEstimatePromptTokens()
	}

	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens

	return usage, nil
}
