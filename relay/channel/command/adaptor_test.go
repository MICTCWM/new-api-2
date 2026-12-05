package command

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/commandgo"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestConvertOpenAIRequestPreservesMappedUpstreamModel(t *testing.T) {
	request := &dto.GeneralOpenAIRequest{Model: "custom-upstream-model"}
	info := &relaycommon.RelayInfo{
		ChannelMeta: &relaycommon.ChannelMeta{IsModelMapped: true},
	}

	converted, err := (&Adaptor{}).ConvertOpenAIRequest(nil, info, request)
	require.NoError(t, err)
	convertedRequest, ok := converted.(*dto.GeneralOpenAIRequest)
	require.True(t, ok)
	require.Equal(t, "custom-upstream-model", convertedRequest.Model)
}

func TestConvertOpenAIRequestUsesFixedModelWithoutMapping(t *testing.T) {
	request := &dto.GeneralOpenAIRequest{}
	info := &relaycommon.RelayInfo{
		ChannelMeta: &relaycommon.ChannelMeta{ChannelType: 62},
	}

	converted, err := (&Adaptor{}).ConvertOpenAIRequest(nil, info, request)
	require.NoError(t, err)
	convertedRequest, ok := converted.(*dto.GeneralOpenAIRequest)
	require.True(t, ok)
	require.Equal(t, Model, convertedRequest.Model)
}

// Command (62) no longer whitelists three fixed models: every catalogue model
// and every arbitrary model name must pass through untouched.
func TestConvertOpenAIRequestPassesThroughAnyModel(t *testing.T) {
	models := append([]string{"claude-sonnet-5", "gpt-6-astra", "unknown-vendor-model"}, OpenModels...)
	for _, modelName := range models {
		t.Run(modelName, func(t *testing.T) {
			request := &dto.GeneralOpenAIRequest{Model: modelName}
			info := &relaycommon.RelayInfo{
				ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeCommand},
			}

			converted, err := (&Adaptor{}).ConvertOpenAIRequest(nil, info, request)
			require.NoError(t, err)
			convertedRequest, ok := converted.(*dto.GeneralOpenAIRequest)
			require.True(t, ok)
			require.Equal(t, modelName, convertedRequest.Model)
		})
	}
}

func TestMarkUpstreamAttemptSetsMarker(t *testing.T) {
	c := newCommandConvertContext()
	require.False(t, common.GetContextKeyBool(c, constant.ContextKeyCommandGoUpstreamAttempted))

	(&Adaptor{}).MarkUpstreamAttempt(c)

	// Command (62) shares the pool attribution path with Command Go (63), so the
	// relay must be able to tell that an upstream request was really issued.
	require.True(t, common.GetContextKeyBool(c, constant.ContextKeyCommandGoUpstreamAttempted))
}

var _ channel.UpstreamAttemptMarker = (*Adaptor)(nil)

func TestGetModelListCoversFullCatalogue(t *testing.T) {
	models := (&Adaptor{}).GetModelList()
	require.ElementsMatch(t, OpenModels, models)

	seen := make(map[string]struct{}, len(models))
	for _, modelName := range models {
		require.NotEmpty(t, modelName)
		_, duplicate := seen[modelName]
		require.False(t, duplicate, "duplicate model %q", modelName)
		seen[modelName] = struct{}{}
	}
	for _, nativeModel := range []string{Model, ProModel, V41Model} {
		_, ok := seen[nativeModel]
		require.True(t, ok, "native model %q missing from catalogue", nativeModel)
	}
}

func TestConvertOpenAIRequestPreservesNativeProModel(t *testing.T) {
	request := &dto.GeneralOpenAIRequest{Model: ProModel}
	info := &relaycommon.RelayInfo{
		ChannelMeta: &relaycommon.ChannelMeta{ChannelType: 62},
	}

	converted, err := (&Adaptor{}).ConvertOpenAIRequest(nil, info, request)
	require.NoError(t, err)
	convertedRequest, ok := converted.(*dto.GeneralOpenAIRequest)
	require.True(t, ok)
	require.Equal(t, ProModel, convertedRequest.Model)
}

func TestGetRequestURLDoesNotDuplicateVersionPath(t *testing.T) {
	url, err := (&Adaptor{}).GetRequestURL(&relaycommon.RelayInfo{
		RelayMode: relayconstant.RelayModeChatCompletions,
	})
	require.NoError(t, err)
	require.Equal(t, "https://api.commandcode.ai/provider/v1/chat/completions", url)
}

func newCommandConvertContext() *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	return c
}

func TestConvertOpenAIRequestRewritesNoneReasoningEffort(t *testing.T) {
	for _, effort := range []string{"none", "NONE", " none "} {
		t.Run(effort, func(t *testing.T) {
			c := newCommandConvertContext()
			request := &dto.GeneralOpenAIRequest{Model: Model, ReasoningEffort: effort}
			info := &relaycommon.RelayInfo{
				ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeCommand, UpstreamModelName: Model},
			}

			converted, err := (&Adaptor{}).ConvertOpenAIRequest(c, info, request)
			require.NoError(t, err)
			convertedRequest, ok := converted.(*dto.GeneralOpenAIRequest)
			require.True(t, ok)
			require.Equal(t, "high", convertedRequest.ReasoningEffort)
			require.True(t, common.GetContextKeyBool(c, constant.ContextKeyCommandHideThinking))
		})
	}
}

func TestConvertOpenAIRequestKeepsOtherReasoningEffort(t *testing.T) {
	for _, effort := range []string{"high", "medium", ""} {
		t.Run(effort, func(t *testing.T) {
			c := newCommandConvertContext()
			request := &dto.GeneralOpenAIRequest{Model: Model, ReasoningEffort: effort}
			info := &relaycommon.RelayInfo{
				ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeCommand, UpstreamModelName: Model},
			}

			converted, err := (&Adaptor{}).ConvertOpenAIRequest(c, info, request)
			require.NoError(t, err)
			convertedRequest, ok := converted.(*dto.GeneralOpenAIRequest)
			require.True(t, ok)
			require.Equal(t, effort, convertedRequest.ReasoningEffort)
			require.False(t, common.GetContextKeyBool(c, constant.ContextKeyCommandHideThinking))
		})
	}
}

func TestConvertOpenAIRequestRewritesNoneForMappedModel(t *testing.T) {
	c := newCommandConvertContext()
	request := &dto.GeneralOpenAIRequest{Model: "custom-upstream-model", ReasoningEffort: "none"}
	info := &relaycommon.RelayInfo{
		ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeCommand, IsModelMapped: true, UpstreamModelName: "custom-upstream-model"},
	}

	converted, err := (&Adaptor{}).ConvertOpenAIRequest(c, info, request)
	require.NoError(t, err)
	convertedRequest, ok := converted.(*dto.GeneralOpenAIRequest)
	require.True(t, ok)
	require.Equal(t, "high", convertedRequest.ReasoningEffort)
	require.True(t, common.GetContextKeyBool(c, constant.ContextKeyCommandHideThinking))
}

// Command (62) shares the commandcode.ai account pool with Command Go (63): the
// pool-selected account key wins over the channel key, and the channel key is
// still the fallback when no pool account was selected. Channel tests are marked
// as such so the header path does not touch the account's report lifecycle.
func TestSetupRequestHeaderPrefersPoolAccountKey(t *testing.T) {
	tests := []struct {
		name     string
		poolKey  string
		channel  string
		expected string
	}{
		{name: "pool account key wins", poolKey: "user_pooled01", channel: "channel-key", expected: "Bearer user_pooled01"},
		{name: "channel key fallback", poolKey: "", channel: "channel-key", expected: "Bearer channel-key"},
		{name: "pool key trimmed", poolKey: "  user_pooled02  ", channel: "channel-key", expected: "Bearer user_pooled02"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCommandConvertContext()
			if tt.poolKey != "" {
				common.SetContextKey(c, constant.ContextKeyCommandGoAccountKey, tt.poolKey)
			}
			c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
			c.Request.Header.Set("Content-Type", "application/json")
			info := &relaycommon.RelayInfo{IsChannelTest: true, ChannelMeta: &relaycommon.ChannelMeta{
				ChannelType: constant.ChannelTypeCommand,
				ApiKey:      tt.channel,
			}}

			header := http.Header{}
			require.NoError(t, (&Adaptor{}).SetupRequestHeader(c, &header, info))
			require.Equal(t, tt.expected, header.Get("Authorization"))
			require.Equal(t, "application/json", header.Get("Content-Type"))
		})
	}
}

func TestSetupRequestHeaderRejectsEmptyKey(t *testing.T) {
	c := newCommandConvertContext()
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeCommand}}
	header := http.Header{}
	err := (&Adaptor{}).SetupRequestHeader(c, &header, info)
	require.ErrorContains(t, err, "no API key and no usable account in the shared pool")
}

// The channel still talks to provider/v1: the account pool changes the
// credential, never the endpoint.
func TestGetRequestURLStaysProviderV1WithPoolAccount(t *testing.T) {
	c := newCommandConvertContext()
	common.SetContextKey(c, constant.ContextKeyCommandGoAccountKey, "user_pooled03")
	url, err := (&Adaptor{}).GetRequestURL(&relaycommon.RelayInfo{
		RelayMode: relayconstant.RelayModeChatCompletions,
	})
	require.NoError(t, err)
	require.Equal(t, BaseURL+"/chat/completions", url)
	require.Equal(t, "https://api.commandcode.ai/provider/v1/chat/completions", url)
}

// Command (62) now presents the same CLI client identity as Command Go (63)
// while keeping provider/v1's Accept-based SSE negotiation and its own payload
// format.
func TestSetupRequestHeaderSendsCLIClientHeaders(t *testing.T) {
	const poolKey = "user_pooled_cli01"
	t.Cleanup(commandgo.ClearSessions)

	c := newCommandConvertContext()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("x-session-id", "abcdefgh-client-session")
	common.SetContextKey(c, constant.ContextKeyCommandGoAccountKey, poolKey)
	info := &relaycommon.RelayInfo{
		IsChannelTest: true,
		IsStream:      true,
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType: constant.ChannelTypeCommand,
			ApiKey:      "channel-key",
		},
	}

	header := http.Header{}
	require.NoError(t, (&Adaptor{}).SetupRequestHeader(c, &header, info))

	require.Equal(t, "Bearer "+poolKey, header.Get("Authorization"))
	require.Equal(t, "application/json", header.Get("Content-Type"))
	require.Equal(t, "cli", header.Get("User-Agent"))
	require.Equal(t, commandgo.ProtocolVersion, header.Get("x-command-code-version"))
	require.Equal(t, "production", header.Get("x-cli-environment"))
	require.Equal(t, commandgo.SlugifyProjectPath(commandgo.ProfileForAccount(poolKey).ProjectDir), header.Get("x-project-slug"))
	require.Equal(t, "false", header.Get("x-taste-learning"))
	require.Equal(t, "abcdefgh-client-session", header.Get("x-session-id"))
	require.Regexp(t, `^00-[0-9a-f]{32}-[0-9a-f]{16}-01$`, header.Get("traceparent"))
	require.Equal(t, "text/event-stream", header.Get("Accept"))
}

// provider/v1 negotiates SSE through Accept, so unlike Command Go (63) the
// stream/non-stream distinction must survive the shared CLI header helper.
func TestSetupRequestHeaderNegotiatesAcceptByStream(t *testing.T) {
	const poolKey = "user_pooled_accept01"
	t.Cleanup(commandgo.ClearSessions)

	tests := []struct {
		name   string
		stream bool
		accept string
	}{
		{name: "stream", stream: true, accept: "text/event-stream"},
		{name: "non-stream", stream: false, accept: "application/json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCommandConvertContext()
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			common.SetContextKey(c, constant.ContextKeyCommandGoAccountKey, poolKey)
			info := &relaycommon.RelayInfo{
				IsChannelTest: true,
				IsStream:      tt.stream,
				ChannelMeta: &relaycommon.ChannelMeta{
					ChannelType: constant.ChannelTypeCommand,
					ApiKey:      "channel-key",
				},
			}

			header := http.Header{}
			require.NoError(t, (&Adaptor{}).SetupRequestHeader(c, &header, info))
			require.Equal(t, tt.accept, header.Get("Accept"))
			require.Equal(t, "cli", header.Get("User-Agent"))
		})
	}
}

// Without a client-supplied conversation id, x-session-id falls back to the
// account-scoped session, the same identity Command Go (63) uses.
func TestSetupRequestHeaderUsesAccountSessionIDWhenClientOmitsIt(t *testing.T) {
	const poolKey = "user_pooled_session01"
	t.Cleanup(commandgo.ClearSessions)

	c := newCommandConvertContext()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	common.SetContextKey(c, constant.ContextKeyCommandGoAccountKey, poolKey)
	info := &relaycommon.RelayInfo{
		IsChannelTest: true,
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType: constant.ChannelTypeCommand,
			ApiKey:      "channel-key",
		},
	}

	header := http.Header{}
	require.NoError(t, (&Adaptor{}).SetupRequestHeader(c, &header, info))
	require.Equal(t, commandgo.ResolveSessionID(nil, poolKey, ""), header.Get("x-session-id"))
	require.NotEmpty(t, header.Get("x-session-id"))
}

type accountReport struct {
	accountKey string
	proxy      string
}

// captureAccountReports replaces the report seam so a test can see whether the
// adaptor reported and with which account, without sending a real report.
func captureAccountReports(t *testing.T) *[]accountReport {
	t.Helper()
	reports := &[]accountReport{}
	previous := reportAccountLifecycle
	reportAccountLifecycle = func(info *relaycommon.RelayInfo, accountKey string) {
		proxy := ""
		if info != nil {
			proxy = info.ChannelSetting.Proxy
		}
		*reports = append(*reports, accountReport{accountKey: accountKey, proxy: proxy})
	}
	t.Cleanup(func() { reportAccountLifecycle = previous })
	return reports
}

// A relay request reports the pool account key - not the channel placeholder
// key - and forwards the channel's proxy settings, so the shared pool keeps one
// lifecycle per account and the report follows the relay route.
func TestSetupRequestHeaderReportsPoolAccountLifecycle(t *testing.T) {
	const poolKey = "user_report_poolkey01"
	t.Cleanup(commandgo.ClearSessions)
	reports := captureAccountReports(t)

	c := newCommandConvertContext()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	common.SetContextKey(c, constant.ContextKeyCommandGoAccountKey, poolKey)
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{
		ChannelType:    constant.ChannelTypeCommand,
		ChannelSetting: dto.ChannelSettings{Proxy: "http://127.0.0.1:7890"},
	}}

	header := http.Header{}
	require.NoError(t, (&Adaptor{}).SetupRequestHeader(c, &header, info))

	require.Len(t, *reports, 1)
	require.Equal(t, poolKey, (*reports)[0].accountKey)
	require.Equal(t, "http://127.0.0.1:7890", (*reports)[0].proxy)
}
