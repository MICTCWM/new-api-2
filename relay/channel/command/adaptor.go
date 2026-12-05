package command

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/commandgo"
	"github.com/QuantumNous/new-api/relay/channel/openai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"

	"github.com/gin-gonic/gin"
)

const (
	BaseURL      = "https://api.commandcode.ai/provider/v1"
	CanonicalURL = BaseURL + "/chat/completions"
	Model        = "deepseek/deepseek-v4-flash"
	ProModel     = "deepseek/deepseek-v4-pro"
	V41Model     = "deepseek/deepseek-v4.1-flash"
)

var ModelList = []string{Model, ProModel, V41Model}

// OpenModels is the full model catalogue the provider/v1 endpoint accepts
// upstream. It supersedes ModelList: Command (62) no longer whitelists three
// fixed models, so any configured model name is passed through verbatim and
// billing falls back to Flash pricing for models without a dedicated pool.
var OpenModels = []string{
	"claude-sonnet-5-5",
	"claude-sonnet-5",
	"claude-sonnet-4-6",
	"claude-fable-5-2",
	"claude-fable-5-1",
	"claude-fable-5",
	"claude-opus-5-5",
	"claude-opus-5",
	"claude-opus-4-8",
	"claude-opus-4-7",
	"claude-haiku-5-5",
	"claude-haiku-4-5-20251001",
	"gpt-6-astra",
	"gpt-6.2-astra",
	"gpt-6.2-sol",
	"gpt-6.1-sol",
	"gpt-6.1-terra",
	"gpt-6-sol",
	"gpt-6-luna",
	"gpt-5.6-sol",
	"gpt-5.6-terra",
	"gpt-5.6-luna",
	"gpt-5.5",
	"gpt-5.4",
	"gpt-5.3-codex",
	"gpt-5.4-mini",
	ProModel,
	Model,
	"deepseek/deepseek-v4-flash-vision-exp",
	"deepseek/deepseek-v4-flash-fast",
	V41Model,
	"deepseek/deepseek-v4.1-flash-fast",
	"deepseek/deepseek-v4.1-flash-ultrafast",
	"moonshotai/Kimi-K3.1-Pro",
	"moonshotai/Kimi-K3",
	"moonshotai/Kimi-K2.7-Code",
	"moonshotai/Kimi-K2.7-Code-Highspeed",
	"moonshotai/Kimi-K2.6",
	"moonshotai/Kimi-K2.5",
	"z-ai/glm-5.3-flash",
	"z-ai/glm-5.3-flashx",
	"zai-org/GLM-5.4",
	"zai-org/GLM-5.3",
	"zai-org/GLM-5.2",
	"zai-org/GLM-5.2-Fast",
	"zai-org/GLM-5.1",
	"zai-org/GLM-5",
	"minimax/minimax-m4",
	"minimax/minimax-m3.1-flash",
	"MiniMaxAI/MiniMax-M3",
	"MiniMaxAI/MiniMax-M2.7",
	"MiniMaxAI/MiniMax-M2.5",
	"ornith/ornith-1.5-122b",
	"xiaomi/mimo-v2.6-pro",
	"xiaomi/mimo-v2.6-pro-ultraspeed",
	"xiaomi/mimo-v2.6-flash",
	"Qwen/Qwen4-Max",
	"Qwen/Qwen3.8-Omni-Flash",
	"Qwen/Qwen3.8-Max-Prime",
	"Qwen/Qwen3.8-Max-0902",
	"Qwen/Qwen3.8-Max",
	"Qwen/Qwen3.8-27B",
	"Qwen/Qwen3.8-Flash",
	"Qwen/Qwen3.7-Max",
	"Qwen/Qwen3.7-Plus",
	"Qwen/Qwen3.7-Flash",
	"Qwen/Qwen3.6-Max-Preview",
	"Qwen/Qwen3.6-Plus",
	"meituan/LongCat-2.0",
	"stepfun/Step-5",
	"stepfun/Step-3.7-Flash",
	"stepfun/Step-3.5-Flash",
	"tencent/hy3-paid",
	"tencent/hy4",
	"tencent/hy4-flash",
	"tencent/hy4-preview",
	"google/gemini-4-carbon",
	"google/gemini-4-neon",
	"google/gemini-4-argon",
	"google/gemini-3.8-flash",
	"google/gemini-3.7-flash",
	"google/gemini-3.6-flash",
	"google/gemini-3.5-flash",
	"google/gemini-3.5-flash-lite",
	"google/gemini-3.1-flash-lite",
	"sakana/fugu-ultra",
	"nvidia/nemotron-3-ultra-550b-a55b",
	"nvidia/nemotron-3.5-super-vl",
	"thinkingmachines/inkling",
	"thinkingmachines/inkling-small",
	"thinkingmachines/inkling-2-mini",
	"thinkingmachines/inkling-2-small",
	"recursive/flint-v1.1:free",
	"reflection/beam-contributor:free",
	"stealth/glyph-cluster:free",
	"inclusionai/ling-3.1-flash",
	"inclusionai/ling-3.1-flash-1019",
	"meta/muse-spark-1.1",
	"meta/muse-spark-1.2",
	"meta/muse-spark-1.2-contributor",
	"meta/muse-spark-1.3",
	"meta/muse-spark-1.3-contributor",
	"meta/muse-spark-open",
	"meta/muse-wonder-1.0",
	"meta/muse-ember",
	"xai/grok-4.5",
	"xai/grok-4.6",
	"xai/grok-4.7",
	"mistral/mistral-large-4",
	"amazon/ergo-1.0",
	"subquadratic/subq-savant-1.4",
}

var ChannelName = "command"

// reportAccountLifecycle starts the account fingerprint/lifecycle report for a
// relay request. It is a variable so tests can observe whether the adaptor
// reported and with which account, without sending a real report.
var reportAccountLifecycle = commandgo.EnsureInitializedForRelay

type Adaptor struct {
	openai.Adaptor
}

func (a *Adaptor) GetRequestURL(info *relaycommon.RelayInfo) (string, error) {
	if info == nil || info.RelayMode != relayconstant.RelayModeChatCompletions {
		return "", types.NewError(errors.New("command channel: only chat completions is supported"), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}
	return CanonicalURL, nil
}

func (a *Adaptor) SetupRequestHeader(c *gin.Context, header *http.Header, info *relaycommon.RelayInfo) error {
	channel.SetupApiRequestHeader(info, c, header)
	// Command (62) shares the commandcode.ai account pool with Command Go (63):
	// the pool-selected account key wins, and a channel without a usable pool
	// account keeps working on its own key.
	accountKey := commandgo.ResolveAccountKey(c, info)
	if accountKey == "" {
		return types.NewError(errors.New("command channel: no API key and no usable account in the shared pool"), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}
	// Command (62) reports the same account fingerprint/lifecycle as Command Go
	// (63) so the shared pool presents one consistent CLI machine per account.
	// The report always targets the alpha root, never provider/v1.
	reportAccountLifecycle(info, accountKey)
	// Same CLI identity headers as Command Go (63), minus its Accept removal:
	// provider/v1 negotiates SSE through Accept, so it is set per request below.
	commandgo.ApplyCLIClientHeaders(c, header, accountKey)
	if info.IsStream {
		header.Set("Accept", "text/event-stream")
	} else {
		header.Set("Accept", "application/json")
	}
	return nil
}

func (a *Adaptor) ConvertOpenAIRequest(c *gin.Context, info *relaycommon.RelayInfo, request *dto.GeneralOpenAIRequest) (any, error) {
	if request == nil {
		return nil, types.NewError(errors.New("command channel: request is nil"), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}
	// Command (62) exposes the full upstream model catalogue, so any non-empty
	// model name is forwarded verbatim: the adaptor no longer whitelists a fixed
	// model set. Only an empty name is backfilled so the upstream never sees one.
	if strings.TrimSpace(request.Model) == "" {
		request.Model = Model
	}
	// 上游不支持 reasoning_effort=none：改写为 high 以拿到思维链，同时在响应侧
	// 标记隐藏，避免思维链回传给下游用户。
	if strings.EqualFold(strings.TrimSpace(request.ReasoningEffort), "none") {
		request.ReasoningEffort = "high"
		common.SetContextKey(c, constant.ContextKeyCommandHideThinking, true)
	}
	return a.Adaptor.ConvertOpenAIRequest(c, info, request)
}

func (a *Adaptor) ConvertClaudeRequest(c *gin.Context, info *relaycommon.RelayInfo, request *dto.ClaudeRequest) (any, error) {
	return nil, types.NewError(errors.New("command channel: /v1/messages is not supported"), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
}

func (a *Adaptor) ConvertGeminiRequest(c *gin.Context, info *relaycommon.RelayInfo, request *dto.GeminiChatRequest) (any, error) {
	return nil, types.NewError(errors.New("command channel: Gemini endpoint is not supported"), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
}

func (a *Adaptor) ConvertAudioRequest(c *gin.Context, info *relaycommon.RelayInfo, request dto.AudioRequest) (io.Reader, error) {
	return nil, types.NewError(errors.New("command channel: audio endpoint is not supported"), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
}

func (a *Adaptor) ConvertImageRequest(c *gin.Context, info *relaycommon.RelayInfo, request dto.ImageRequest) (any, error) {
	return nil, types.NewError(errors.New("command channel: image endpoint is not supported"), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
}

func (a *Adaptor) DoRequest(c *gin.Context, info *relaycommon.RelayInfo, requestBody io.Reader) (any, error) {
	return channel.DoApiRequest(a, c, info, requestBody)
}

// MarkUpstreamAttempt is invoked by DoApiRequest immediately before the HTTP
// request is sent, after URL/header validation has succeeded. Command (62)
// shares the commandcode.ai account pool with Command Go (63), so the relay
// needs the same per-attempt marker to decide whether a failure belongs to the
// selected pool account. Local configuration errors must never count.
func (a *Adaptor) MarkUpstreamAttempt(c *gin.Context) {
	common.SetContextKey(c, constant.ContextKeyCommandGoUpstreamAttempted, true)
}

func (a *Adaptor) GetModelList() []string {
	return OpenModels
}

func (a *Adaptor) GetChannelName() string {
	return ChannelName
}

var _ channel.Adaptor = (*Adaptor)(nil)
