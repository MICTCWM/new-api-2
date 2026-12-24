package openai

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOaiResponsesHandlerCountsOutputCallsNotDeclarations(t *testing.T) {
	gin.SetMode(gin.TestMode)
	operation_setting.SetToolPriceForTest("priced_fn", 5.0)
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest("priced_fn")
	})

	body, err := common.Marshal(dto.OpenAIResponsesResponse{
		Tools: []map[string]any{
			{"type": "web_search_preview"},
			{"type": "file_search"},
		},
		Output: []dto.ResponsesOutput{
			{Type: dto.BuildInCallWebSearchCall},
			{Type: dto.BuildInCallWebSearchCall},
			{Type: dto.BuildInCallFunctionCall, Name: "priced_fn"},
			{Type: dto.BuildInCallFunctionCall, Name: "unpriced_fn"},
		},
		Usage: &dto.Usage{InputTokens: 1, OutputTokens: 1, TotalTokens: 2},
	})
	require.NoError(t, err)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	info := &relaycommon.RelayInfo{
		OriginModelName: "gpt-5.1",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearchPreview: {ToolName: dto.BuildInToolWebSearchPreview, CallCount: 0},
				dto.BuildInToolFileSearch:       {ToolName: dto.BuildInToolFileSearch, CallCount: 0},
			},
		},
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(bytes.NewReader(body)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
	}

	usage, apiErr := OaiResponsesHandler(c, info, resp)
	require.Nil(t, apiErr)
	require.NotNil(t, usage)
	assert.Equal(t, 2, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolWebSearchPreview].CallCount)
	assert.Equal(t, 0, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolFileSearch].CallCount)
	require.Contains(t, info.ResponsesUsageInfo.BuiltInTools, "priced_fn")
	assert.Equal(t, 1, info.ResponsesUsageInfo.BuiltInTools["priced_fn"].CallCount)
	assert.NotContains(t, info.ResponsesUsageInfo.BuiltInTools, "unpriced_fn")
}

func TestOaiResponsesHandlerInjectsSimulatedCacheUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body, err := common.Marshal(dto.OpenAIResponsesResponse{
		ID:     "resp_sim",
		Object: "response",
		Status: []byte(`"completed"`),
		Usage: &dto.Usage{
			InputTokens:  3000,
			OutputTokens: 5,
			TotalTokens:  3005,
		},
	})
	require.NoError(t, err)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	info := &relaycommon.RelayInfo{
		OriginModelName:         "kimi-k3",
		FinalRequestRelayFormat: types.RelayFormatOpenAIResponses,
		ChannelMeta:             &relaycommon.ChannelMeta{ChannelId: 7},
	}
	info.ChannelOtherSettings.SimulatedCacheCreationEnabled = true
	info.SimulatedCachePlan = &relaycommon.SimulatedCachePlan{
		Applied:      true,
		BillingInput: 3000,
		HitTokens:    100,
		Creation5m:   60,
		Creation1h:   40,
	}

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(bytes.NewReader(body)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
	}
	usage, apiErr := OaiResponsesHandler(c, info, resp)
	require.Nil(t, apiErr)
	require.NotNil(t, usage)
	assert.Equal(t, 3000, usage.InputTokens)
	assert.Equal(t, 100, usage.InputTokensDetails.CachedTokens)
	assert.Equal(t, 100, usage.InputTokensDetails.CacheWriteTokens)
	assert.Equal(t, 60, usage.ClaudeCacheCreation5mTokens)
	assert.Equal(t, 40, usage.ClaudeCacheCreation1hTokens)

	var got dto.OpenAIResponsesResponse
	require.NoError(t, common.Unmarshal(w.Body.Bytes(), &got))
	require.NotNil(t, got.Usage)
	require.NotNil(t, got.Usage.InputTokensDetails)
	assert.Equal(t, 100, got.Usage.InputTokensDetails.CachedTokens)
	assert.Equal(t, 100, got.Usage.InputTokensDetails.CacheWriteTokens)
	assert.Equal(t, 3000, got.Usage.InputTokens)
	assert.Equal(t, 5, got.Usage.OutputTokens)
	assert.Equal(t, 3005, got.Usage.TotalTokens)
}

func TestOaiResponsesHandlerDeclaredToolsWithoutOutputCountZero(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body, err := common.Marshal(dto.OpenAIResponsesResponse{
		Tools: []map[string]any{
			{"type": "web_search_preview"},
			{"type": "file_search"},
		},
		Output: []dto.ResponsesOutput{
			{Type: "message", Role: "assistant"},
		},
		Usage: &dto.Usage{InputTokens: 1, OutputTokens: 1, TotalTokens: 2},
	})
	require.NoError(t, err)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	info := &relaycommon.RelayInfo{
		OriginModelName: "gpt-5.1",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearchPreview: {ToolName: dto.BuildInToolWebSearchPreview, CallCount: 0},
				dto.BuildInToolFileSearch:       {ToolName: dto.BuildInToolFileSearch, CallCount: 0},
			},
		},
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(bytes.NewReader(body)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
	}

	_, apiErr := OaiResponsesHandler(c, info, resp)
	require.Nil(t, apiErr)
	assert.Equal(t, 0, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolWebSearchPreview].CallCount)
	assert.Equal(t, 0, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolFileSearch].CallCount)
}

func TestOaiResponsesHandlerCountsCompletedImageGenerationOutputs(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body, err := common.Marshal(dto.OpenAIResponsesResponse{
		Status: []byte(`"completed"`),
		Output: []dto.ResponsesOutput{
			{
				Type:   dto.ResponsesOutputTypeImageGenerationCall,
				ID:     "img_1",
				Status: "completed",
				Result: "base64-a",
			},
			{
				Type:   dto.ResponsesOutputTypeImageGenerationCall,
				ID:     "img_2",
				Status: "completed",
				Result: "base64-b",
			},
			{
				Type:   dto.ResponsesOutputTypeImageGenerationCall,
				ID:     "img_empty",
				Status: "completed",
				Result: "",
			},
		},
		Usage: &dto.Usage{InputTokens: 1, OutputTokens: 1, TotalTokens: 2},
	})
	require.NoError(t, err)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	info := &relaycommon.RelayInfo{OriginModelName: "gpt-5.1"}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(bytes.NewReader(body)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
	}

	_, apiErr := OaiResponsesHandler(c, info, resp)
	require.Nil(t, apiErr)
	require.Contains(t, info.ResponsesUsageInfo.BuiltInTools, dto.BuildInToolImageGeneration)
	assert.Equal(t, 2, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolImageGeneration].CallCount)
	assert.False(t, c.GetBool("image_generation_call"))
}

func TestOaiResponsesHandlerIncompleteStatusCommitsZeroImageGeneration(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body, err := common.Marshal(dto.OpenAIResponsesResponse{
		Status: []byte(`"incomplete"`),
		Output: []dto.ResponsesOutput{
			{
				Type:   dto.ResponsesOutputTypeImageGenerationCall,
				ID:     "img_1",
				Status: "completed",
				Result: "base64-a",
			},
		},
		Usage: &dto.Usage{InputTokens: 1, OutputTokens: 1, TotalTokens: 2},
	})
	require.NoError(t, err)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	info := &relaycommon.RelayInfo{
		OriginModelName: "gpt-5.1",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolImageGeneration: {ToolName: dto.BuildInToolImageGeneration, CallCount: 0},
			},
		},
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(bytes.NewReader(body)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
	}

	_, apiErr := OaiResponsesHandler(c, info, resp)
	require.Nil(t, apiErr)
	assert.Equal(t, 0, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolImageGeneration].CallCount)
}

func TestOaiResponsesStreamHandlerInjectsSimulatedCacheUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	event := `{"type":"response.completed","response":{"id":"resp_sim","usage":{"input_tokens":3000,"output_tokens":5,"total_tokens":3005},"output":[]}}`
	delta := `{"type":"response.output_text.delta","delta":"ok"}`
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set(common.RequestIdKey, "responses-sim-cache-stream-test")
	info := &relaycommon.RelayInfo{
		OriginModelName:         "kimi-k3",
		FinalRequestRelayFormat: types.RelayFormatOpenAIResponses,
		DisablePing:             true,
		ChannelMeta:             &relaycommon.ChannelMeta{ChannelId: 7, UpstreamModelName: "kimi-k3"},
	}
	info.ChannelOtherSettings.SimulatedCacheCreationEnabled = true
	info.SimulatedCachePlan = &relaycommon.SimulatedCachePlan{
		Applied:      true,
		BillingInput: 3000,
		HitTokens:    100,
		Creation5m:   60,
		Creation1h:   40,
	}

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader("data: " + delta + "\n\ndata: " + event + "\n\ndata: [DONE]\n\n")),
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
	}
	usage, apiErr := OaiResponsesStreamHandler(c, info, resp)
	require.Nil(t, apiErr)
	require.NotNil(t, usage)
	assert.Equal(t, 100, usage.InputTokensDetails.CachedTokens)
	assert.Equal(t, 100, usage.InputTokensDetails.CacheWriteTokens)
	assert.Contains(t, w.Body.String(), `"cached_tokens":100`)
	assert.Contains(t, w.Body.String(), `"cache_write_tokens":100`)
}

type responsesCacheDeadlineWriter struct {
	gin.ResponseWriter
	info              *relaycommon.RelayInfo
	plannedInScanner  bool
	clearedBeforePlan bool
	deadlineOffset    int
}

func (w *responsesCacheDeadlineWriter) SetWriteDeadline(deadline time.Time) error {
	if w.info.SimulatedCachePlan == nil {
		w.clearedBeforePlan = deadline.IsZero()
		return nil
	}
	if deadline.IsZero() {
		return nil
	}
	mu := w.info.FastFirstToken.WriteMutex()
	if !mu.TryLock() {
		w.plannedInScanner = true
		return nil
	}
	mu.Unlock()
	w.deadlineOffset = w.Size()
	return nil
}

func TestOaiResponsesStreamHandlerSettlesCacheAfterScanner(t *testing.T) {
	withStreamingTimeout(t)
	const channelID = 94027
	oldMemoryCache := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = true
	model.CacheUpdateChannel(&model.Channel{Id: channelID, OtherSettings: `{"simulated_cache_creation_enabled":true}`})
	t.Cleanup(func() {
		model.CacheUpdateChannel(&model.Channel{Id: channelID})
		common.MemoryCacheEnabled = oldMemoryCache
	})

	// 后续 done 回调仍持有 scanner 写锁，此时 completed 不应已推进缓存。
	delta := `{"type":"response.output_text.delta","delta":"ok"}`
	completed := `{"type":"response.completed","response":{"usage":{"input_tokens":3000,"output_tokens":5,"input_tokens_details":{"cached_tokens":100}}}}`
	done := `{"type":"response.done","response":{"id":"resp_final","usage":null}}`
	body := "data: " + delta + "\n\ndata: " + completed + "\n\ndata: " + done + "\n\ndata: [DONE]\n\n"
	c, recorder, resp, info := newOpenAIPlanTestContext(t, body, true, types.RelayFormatOpenAIResponses)
	info.ChannelId = channelID
	info.OriginModelName = "kimi-k3"
	info.ChannelOtherSettings.SimulatedCacheCreationEnabled = true
	info.Request = &dto.OpenAIResponsesRequest{Input: []byte(`"test prompt"`)}
	info.LongContextCounter = common.NewLongContextCounter(1, time.Second)
	info.FastFirstToken = relaycommon.NewFastFirstTokenState("", time.Now().Add(time.Hour))
	defer info.FastFirstToken.WaitEmitters()
	defer info.FastFirstToken.StopEmitter()
	w := &responsesCacheDeadlineWriter{ResponseWriter: c.Writer, info: info}
	c.Writer = w

	usage, apiErr := OaiResponsesStreamHandler(c, info, resp)
	require.Nil(t, apiErr)
	require.NotNil(t, info.SimulatedCachePlan)
	require.NotNil(t, usage)
	require.NotNil(t, usage.InputTokensDetails)
	assert.False(t, w.plannedInScanner)
	assert.True(t, w.clearedBeforePlan, "结算等待前应清除 scanner 留下的写期限")
	assert.Equal(t, 3005, usage.TotalTokens)
	assert.Equal(t, 100, usage.InputTokensDetails.CachedTokens)
	assert.Equal(t, info.SimulatedCachePlan.CreationTotal(), usage.PromptTokensDetails.CacheWriteTokens)
	assert.Equal(t, []string{delta, done}, openaiPlanDataFrames(recorder.Body.String()))
	assert.Equal(t, strings.Index(recorder.Body.String(), "event: response.done"), w.deadlineOffset)
}

func runResponsesImageBillingStream(t *testing.T, events ...string) *relaycommon.RelayInfo {
	t.Helper()
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() {
		constant.StreamingTimeout = oldTimeout
	})

	var body strings.Builder
	for _, event := range events {
		body.WriteString("data: ")
		body.WriteString(event)
		body.WriteString("\n\n")
	}
	body.WriteString("data: [DONE]\n\n")

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set(common.RequestIdKey, "responses-image-billing-test")
	info := &relaycommon.RelayInfo{
		OriginModelName: "gpt-5.1",
		DisablePing:     true,
		ChannelMeta: &relaycommon.ChannelMeta{
			UpstreamModelName: "gpt-5.1",
		},
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body.String())),
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
	}

	_, apiErr := OaiResponsesStreamHandler(c, info, resp)
	require.Nil(t, apiErr)
	require.NotNil(t, info.ResponsesUsageInfo)
	require.Contains(t, info.ResponsesUsageInfo.BuiltInTools, dto.BuildInToolImageGeneration)
	return info
}

func TestOaiResponsesStreamHandlerDeduplicatesCompletedImageOutput(t *testing.T) {
	item := `{"type":"image_generation_call","id":"img_1","call_id":"call_1","status":"completed","result":"base64-a"}`
	info := runResponsesImageBillingStream(
		t,
		`{"type":"response.output_item.done","output_index":0,"item":`+item+`}`,
		`{"type":"response.completed","response":{"status":"completed","output":[`+item+`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	)

	assert.Equal(t, 1, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolImageGeneration].CallCount)
}

func TestOaiResponsesStreamHandlerDiscardsImageOutputOnIncomplete(t *testing.T) {
	info := runResponsesImageBillingStream(
		t,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"image_generation_call","id":"img_1","status":"completed","result":"base64-a"}}`,
		`{"type":"response.incomplete","response":{"status":"incomplete"}}`,
	)

	assert.Equal(t, 0, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolImageGeneration].CallCount)
}

func TestOaiResponsesStreamHandlerDoesNotCountPartialImageEvent(t *testing.T) {
	info := runResponsesImageBillingStream(
		t,
		`{"type":"response.image_generation_call.partial_image","output_index":0,"partial_image_b64":"partial-bytes"}`,
		`{"type":"response.completed","response":{"status":"completed","output":[]}}`,
	)

	assert.Equal(t, 0, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolImageGeneration].CallCount)
}
