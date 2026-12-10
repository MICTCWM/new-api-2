package openai

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel/openrouter"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
)

func sendStreamData(c *gin.Context, info *relaycommon.RelayInfo, data string, forceFormat bool, thinkToContent bool) error {
	return sendStreamDataWith(c, info, data, forceFormat, thinkToContent, false)
}

// sendStreamDataImmediate 与 sendStreamData 走完全相同的思考/正文状态机，只是把
// 写下游的方式换成「立即写出」：不进出站改写规则的文本滞留缓冲。仅供「快速首字」
// 占位帧使用，它必须在上游首 token 之前到达下游。
func sendStreamDataImmediate(c *gin.Context, info *relaycommon.RelayInfo, data string, forceFormat bool, thinkToContent bool) error {
	return sendStreamDataWith(c, info, data, forceFormat, thinkToContent, true)
}

func sendStreamDataWith(c *gin.Context, info *relaycommon.RelayInfo, data string, forceFormat bool, thinkToContent bool, immediate bool) error {
	if data == "" {
		return nil
	}

	writeRaw := helper.StringData
	writeObject := helper.ObjectData
	if immediate {
		writeRaw = helper.StringDataImmediate
		writeObject = helper.ObjectDataImmediate
	}

	// When the Command channel hides thinking, the reasoning must stay in its own
	// delta field so the outbound hook (service.RewriteStreamChunk) can strip it.
	// Folding it into content as <think> text here would leak the chain of
	// thought as plain content that the strip cannot remove, so skip the
	// conversion and leave ThinkingContentInfo untouched, exactly as when
	// thinkToContent is false.
	if thinkToContent && service.ShouldHideCommandThinking(c) {
		thinkToContent = false
	}

	if !forceFormat && !thinkToContent {
		return writeRaw(c, data)
	}

	var lastStreamResponse dto.ChatCompletionsStreamResponse
	if err := common.UnmarshalJsonStr(data, &lastStreamResponse); err != nil {
		return err
	}

	if !thinkToContent {
		return writeObject(c, lastStreamResponse)
	}

	hasThinkingContent := false
	hasContent := false
	var thinkingContent strings.Builder
	for _, choice := range lastStreamResponse.Choices {
		if len(choice.Delta.GetReasoningContent()) > 0 {
			hasThinkingContent = true
			thinkingContent.WriteString(choice.Delta.GetReasoningContent())
		}
		if len(choice.Delta.GetContentString()) > 0 {
			hasContent = true
		}
	}

	// Handle think to content conversion
	if info.ThinkingContentInfo.IsFirstThinkingContent {
		if hasThinkingContent {
			response := lastStreamResponse.Copy()
			for i := range response.Choices {
				// send `think` tag with thinking content
				response.Choices[i].Delta.SetContentString("<think>\n" + thinkingContent.String())
				response.Choices[i].Delta.ReasoningContent = nil
				response.Choices[i].Delta.Reasoning = nil
			}
			info.ThinkingContentInfo.IsFirstThinkingContent = false
			info.ThinkingContentInfo.HasSentThinkingContent = true
			return writeObject(c, response)
		}
	}

	if lastStreamResponse.Choices == nil || len(lastStreamResponse.Choices) == 0 {
		return writeObject(c, lastStreamResponse)
	}

	// Process each choice
	for i, choice := range lastStreamResponse.Choices {
		// Handle transition from thinking to content
		// only send `</think>` tag when previous thinking content has been sent
		if hasContent && !info.ThinkingContentInfo.SendLastThinkingContent && info.ThinkingContentInfo.HasSentThinkingContent {
			response := lastStreamResponse.Copy()
			for j := range response.Choices {
				response.Choices[j].Delta.SetContentString("\n</think>\n")
				response.Choices[j].Delta.ReasoningContent = nil
				response.Choices[j].Delta.Reasoning = nil
			}
			info.ThinkingContentInfo.SendLastThinkingContent = true
			writeObject(c, response)
		}

		// Convert reasoning content to regular content if any
		if len(choice.Delta.GetReasoningContent()) > 0 {
			lastStreamResponse.Choices[i].Delta.SetContentString(choice.Delta.GetReasoningContent())
			lastStreamResponse.Choices[i].Delta.ReasoningContent = nil
			lastStreamResponse.Choices[i].Delta.Reasoning = nil
		} else if !hasThinkingContent && !hasContent {
			// flush thinking content
			lastStreamResponse.Choices[i].Delta.ReasoningContent = nil
			lastStreamResponse.Choices[i].Delta.Reasoning = nil
		}
	}

	return writeObject(c, lastStreamResponse)
}

// fastFirstTokenWriter 返回「快速首字」占位帧的写入器：复用 sendStreamData 的
// 思考/正文状态机（只把写出改成立即写出），因此 thinking_to_content 渠道会把占位
// 词折叠进 <think> 正文，与后续真实帧保持同一套折叠状态。
//
// 入口层（relay.TextHelper）在发上游请求之前就会通过 Adaptor.FastFirstTokenWriter
// 装上它，保证占位帧不必等上游响应头。
func fastFirstTokenWriter(info *relaycommon.RelayInfo) func(*gin.Context) error {
	return func(target *gin.Context) error {
		chunk := helper.BuildFastFirstTokenChunk(target, info, info.FastFirstToken)
		data, marshalErr := common.Marshal(chunk)
		if marshalErr != nil {
			return marshalErr
		}
		return sendStreamDataImmediate(target, info, string(data), info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent)
	}
}

// FastFirstTokenWriter 实现 helper.FastFirstTokenWriterProvider：让占位帧写入器在
// 请求入口就能装上，而不是等上游响应头回来进入流处理阶段。
func (a *Adaptor) FastFirstTokenWriter(info *relaycommon.RelayInfo) func(*gin.Context) error {
	return fastFirstTokenWriter(info)
}

func OaiStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	if resp == nil || resp.Body == nil {
		logger.LogError(c, "invalid response or response body")
		return nil, types.NewOpenAIError(fmt.Errorf("invalid response"), types.ErrorCodeBadResponse, http.StatusInternalServerError)
	}

	defer service.CloseResponseBodyGracefully(resp)

	model := info.UpstreamModelName
	var responseId string
	var createAt int64 = 0
	var systemFingerprint string
	var containStreamUsage bool
	var responseTextBuilder strings.Builder
	var toolCount int
	var usage = &dto.Usage{}
	var lastStreamData string
	var secondLastStreamData string // 存储倒数第二个stream data，用于音频模型
	seenStreamToolCalls := make(map[string]struct{})
	var streamFunctionCallNames []string

	// 检查是否为音频模型
	isAudioModel := strings.Contains(strings.ToLower(model), "audio")

	// 快速首字：渠道开启且是 chat 流式请求时，在 0.5~1.4s 窗口内先向下游吐一个
	// 思考占位词。占位帧仍走 sendStreamData 的思考/正文状态机，因此
	// thinking_to_content 渠道会把它折叠成 <think> 正文；Command 隐藏思考渠道
	// 不启用（见 helper.FastFirstTokenEligible）。
	helper.PrepareFastFirstToken(c, info, fastFirstTokenWriter(info))

	scannerErr := helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {
		if lastStreamData != "" {
			if err := HandleStreamFormat(c, info, lastStreamData, info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent); err != nil {
				common.SysLog("error handling stream format: " + err.Error())
				sr.Error(err)
			}
		}
		if len(data) > 0 {
			// 对音频模型，保存倒数第二个stream data
			if isAudioModel && lastStreamData != "" {
				secondLastStreamData = lastStreamData
			}

			lastStreamData = data
			collectStreamFunctionCallNames(data, seenStreamToolCalls, &streamFunctionCallNames)
			if err := processTokenData(info.RelayMode, data, &responseTextBuilder, &toolCount); err != nil {
				logger.LogError(c, "error processing stream token data: "+err.Error())
				sr.Error(err)
			} else {
				service.UpdateConnectionOutputText(info.RequestId, responseTextBuilder.String(), info.UpstreamModelName, toolCount*7)
			}
		}
	})

	if scannerErr != nil {
		// The scanner already emitted an SSE error (or returned a 502/504 when
		// nothing was written yet). Do not synthesize usage or send [DONE].
		return nil, scannerErr
	}

	// 对音频模型，从倒数第二个stream data中提取usage信息
	if isAudioModel && secondLastStreamData != "" {
		var streamResp struct {
			Usage *dto.Usage `json:"usage"`
		}
		err := common.Unmarshal([]byte(secondLastStreamData), &streamResp)
		if err == nil && streamResp.Usage != nil && service.ValidUsage(streamResp.Usage) {
			usage = streamResp.Usage
			containStreamUsage = true

			if common.DebugEnabled {
				logger.LogDebug(c, "Audio model usage extracted from second last SSE: PromptTokens=%d, CompletionTokens=%d, TotalTokens=%d, InputTokens=%d, OutputTokens=%d",
					usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens,
					usage.InputTokens, usage.OutputTokens)
			}
		}
	}

	// 处理最后的响应
	shouldSendLastResp := true
	if err := handleLastResponse(lastStreamData, &responseId, &createAt, &systemFingerprint, &model, &usage,
		&containStreamUsage, info, &shouldSendLastResp); err != nil {
		logger.LogError(c, fmt.Sprintf("error handling last response: %s, lastStreamData: [%s]", err.Error(), lastStreamData))
	}

	// 规划模拟缓存创建（openai 语义）。规划生效时注入 usage；若最后一帧自带 usage，
	// 同步重写该帧的 usage 字段；网关补发的 final usage 帧在 HandleFinalResponse 从
	// 注入后的 usage 构造。不新增/删除帧，不改动帧顺序。
	if service.ValidUsage(usage) {
		mshApplied := service.ApplyUpstreamMshCacheUsage(info, usage)
		plan := service.PlanSimulatedCacheCreation(info,
			usage.PromptTokens,
			usage.PromptTokensDetails.CachedTokens,
			usage.PromptTokensDetails.CacheCreationTokensTotal(),
			usage.ClaudeCacheCreation5mTokens,
			usage.ClaudeCacheCreation1hTokens)
		if plan != nil {
			service.ApplyPlanToUsage(plan, usage)
			if rewritten, rewriteErr := relaycommon.ReplaceTopLevelUsageRawJSON([]byte(lastStreamData), usage); rewriteErr == nil {
				lastStreamData = string(rewritten)
			}
		} else if mshApplied {
			if rewritten, rewriteErr := relaycommon.ReplaceTopLevelUsageRawJSON([]byte(lastStreamData), usage); rewriteErr == nil {
				lastStreamData = string(rewritten)
			}
		}
	}

	if info.RelayFormat == types.RelayFormatOpenAI {
		if shouldSendLastResp {
			_ = sendStreamData(c, info, lastStreamData, info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent)
		}
	}

	if !containStreamUsage {
		usage = service.ResponseText2Usage(c, responseTextBuilder.String(), info.UpstreamModelName, info.GetEstimatePromptTokens())
		usage.CompletionTokens += toolCount * 7
	}

	applyUsagePostProcessing(info, usage, common.StringToByteSlice(lastStreamData))
	// 上游没有在流里返回 usage 时，上面的规划块不会执行；此时 usage 是本地估算的，
	// 必须再规划一次，否则客户端 final usage 没有创建字段，而结算阶段仍会按创建扣费。
	if !containStreamUsage && service.ValidUsage(usage) {
		service.ApplyUpstreamMshCacheUsage(info, usage)
		plan := service.PlanSimulatedCacheCreation(info,
			usage.PromptTokens,
			usage.PromptTokensDetails.CachedTokens,
			usage.PromptTokensDetails.CacheCreationTokensTotal(),
			usage.ClaudeCacheCreation5mTokens,
			usage.ClaudeCacheCreation1hTokens)
		if plan != nil {
			service.ApplyPlanToUsage(plan, usage)
		}
	}

	for _, name := range streamFunctionCallNames {
		info.CountBillableToolCall(dto.BuildInCallFunctionCall, name)
	}

	HandleFinalResponse(c, info, lastStreamData, responseId, createAt, model, systemFingerprint, usage, containStreamUsage)

	return usage, nil
}

func collectStreamFunctionCallNames(data string, seen map[string]struct{}, names *[]string) {
	var streamResponse dto.ChatCompletionsStreamResponse
	if err := common.UnmarshalJsonStr(data, &streamResponse); err != nil {
		return
	}
	for _, choice := range streamResponse.Choices {
		for i, tc := range choice.Delta.ToolCalls {
			name := tc.Function.Name
			if name == "" {
				continue
			}
			toolIdx := i
			if tc.Index != nil {
				toolIdx = *tc.Index
			}
			key := fmt.Sprintf("%d-%d", choice.Index, toolIdx)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			*names = append(*names, name)
		}
	}
}

func OpenaiHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	var simpleResponse dto.OpenAITextResponse
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeReadResponseBodyFailed, http.StatusInternalServerError)
	}
	logger.LogDebug(c, "upstream response body: %s", responseBody)
	// Unmarshal to simpleResponse
	if info.ChannelType == constant.ChannelTypeOpenRouter && info.ChannelOtherSettings.IsOpenRouterEnterprise() {
		// 尝试解析为 openrouter enterprise
		var enterpriseResponse openrouter.OpenRouterEnterpriseResponse
		err = common.Unmarshal(responseBody, &enterpriseResponse)
		if err != nil {
			return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
		}
		if enterpriseResponse.Success {
			responseBody = enterpriseResponse.Data
		} else {
			logger.LogError(c, fmt.Sprintf("openrouter enterprise response success=false, data: %s", enterpriseResponse.Data))
			return nil, types.NewOpenAIError(fmt.Errorf("openrouter response success=false"), types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
		}
	}

	err = common.Unmarshal(responseBody, &simpleResponse)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}

	if oaiError := simpleResponse.GetOpenAIError(); oaiError != nil && oaiError.Type != "" {
		return nil, types.WithOpenAIError(*oaiError, resp.StatusCode)
	}

	for _, choice := range simpleResponse.Choices {
		if choice.FinishReason == constant.FinishReasonContentFilter {
			common.SetContextKey(c, constant.ContextKeyAdminRejectReason, "openai_finish_reason=content_filter")
			break
		}
	}

	for _, choice := range simpleResponse.Choices {
		for _, tc := range choice.Message.ParseToolCalls() {
			info.CountBillableToolCall(dto.BuildInCallFunctionCall, tc.Function.Name)
		}
	}

	forceFormat := false
	if info.ChannelSetting.ForceFormat {
		forceFormat = true
	}

	usageModified := false
	if simpleResponse.Usage.PromptTokens == 0 {
		completionTokens := simpleResponse.Usage.CompletionTokens
		if completionTokens == 0 {
			for _, choice := range simpleResponse.Choices {
				ctkm := service.CountTextToken(choice.Message.StringContent()+choice.Message.GetReasoningContent(), info.UpstreamModelName)
				completionTokens += ctkm
			}
		}
		simpleResponse.Usage = dto.Usage{
			PromptTokens:     info.GetEstimatePromptTokens(),
			CompletionTokens: completionTokens,
			TotalTokens:      info.GetEstimatePromptTokens() + completionTokens,
		}
		usageModified = true
	}

	applyUsagePostProcessing(info, &simpleResponse.Usage, responseBody)

	// 上游 Msh 分档头优先于 body 的聚合写入量；模拟缓存开启时该调用自动跳过，
	// 仍由下面的本地 plan 接管。
	mshApplied := service.ApplyUpstreamMshCacheUsage(info, &simpleResponse.Usage)

	// 规划模拟缓存创建（openai 语义：prompt_tokens 已含 cached 与 cache-write），
	// 生效时绝对赋值到 simpleResponse.Usage；规划不生效时上游原值保持不变。
	plan := service.PlanSimulatedCacheCreation(info,
		simpleResponse.Usage.PromptTokens,
		simpleResponse.Usage.PromptTokensDetails.CachedTokens,
		simpleResponse.Usage.PromptTokensDetails.CacheCreationTokensTotal(),
		simpleResponse.Usage.ClaudeCacheCreation5mTokens,
		simpleResponse.Usage.ClaudeCacheCreation1hTokens)
	if plan != nil {
		service.ApplyPlanToUsage(plan, &simpleResponse.Usage)
	}

	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		if (plan != nil || mshApplied) && !forceFormat && !usageModified {
			// 只替换原始 JSON 的 usage 字段，其余字节保持不变。
			if rewritten, rewriteErr := relaycommon.ReplaceTopLevelUsageRawJSON(responseBody, &simpleResponse.Usage); rewriteErr == nil {
				responseBody = rewritten
			}
		}
		if usageModified {
			var bodyMap map[string]interface{}
			err = common.Unmarshal(responseBody, &bodyMap)
			if err != nil {
				return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
			}
			bodyMap["usage"] = simpleResponse.Usage
			responseBody, _ = common.Marshal(bodyMap)
		}
		if forceFormat {
			responseBody, err = common.Marshal(simpleResponse)
			if err != nil {
				return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
			}
		} else {
			break
		}
	case types.RelayFormatClaude:
		convertResult, err := relayconvert.ConvertResponse(c, info, types.RelayFormatClaude, &simpleResponse)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		claudeRespStr, err := common.Marshal(convertResult.Value)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		responseBody = claudeRespStr
	case types.RelayFormatGemini:
		convertResult, err := relayconvert.ConvertResponse(c, info, types.RelayFormatGemini, &simpleResponse)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		geminiRespStr, err := common.Marshal(convertResult.Value)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		responseBody = geminiRespStr
	}

	service.IOCopyBytesGracefully(c, resp, responseBody)

	return &simpleResponse.Usage, nil
}
