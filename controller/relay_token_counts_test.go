package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type observedChatRequest struct {
	*dto.GeneralOpenAIRequest
	calls int
}

func (r *observedChatRequest) GetTokenCountMeta() *types.TokenCountMeta {
	r.calls++
	return r.GeneralOpenAIRequest.GetTokenCountMeta()
}

func chatCountFixture(t testing.TB, stream bool, content any) (*gin.Context, *relaycommon.RelayInfo, *observedChatRequest) {
	t.Helper()
	old := constant.CountToken
	constant.CountToken = false
	t.Cleanup(func() { constant.CountToken = old })
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	maxTokens := uint(777)
	req := &observedChatRequest{GeneralOpenAIRequest: &dto.GeneralOpenAIRequest{
		Model: "gpt-4o-mini", Messages: []dto.Message{{Role: "user", Content: content}},
		MaxTokens: &maxTokens, Stream: &stream,
	}}
	common.SetContextKey(c, constant.ContextKeyOriginalModel, req.Model)
	info := &relaycommon.RelayInfo{Request: req, OriginModelName: req.Model, IsStream: stream,
		RelayMode: relayconstant.RelayModeChatCompletions, RelayFormat: types.RelayFormatOpenAI}
	return c, info, req
}

func TestChatPromptCountsStreamAndCapacity(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		sensitive, countToken bool
	}{{"disabled", false, false}, {"sensitive check", true, false}, {"enabled", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			c, info, req := chatCountFixture(t, true, "hello")
			constant.CountToken = tc.countToken
			meta := fastTokenCountMetaForPricing(req.GeneralOpenAIRequest)
			if tc.sensitive || tc.countToken {
				meta = req.GetTokenCountMeta()
			}
			counts := requestTokenCounts{request: req}
			precharge, err := counts.estimatePrompt(c, info, meta, tc.countToken)
			require.NoError(t, err)
			want := service.CountTextToken("user\nhello", req.Model) + 6
			assert.Equal(t, want, info.GetEstimatePromptTokens())
			assert.Equal(t, 777, meta.MaxTokens)
			if tc.countToken {
				assert.Equal(t, want, precharge)
				return
			}
			assert.Zero(t, precharge)
			if tc.sensitive {
				assert.Equal(t, "user\nhello", meta.CombineText)
			} else {
				assert.Empty(t, meta.CombineText)
			}
			for range 2 {
				common.SetContextKey(c, constant.ContextKeyPromptTokens, 0)
				got, err := counts.estimateCapacity(c, info)
				require.NoError(t, err)
				assert.Equal(t, want, got)
				assert.Equal(t, want, common.GetContextKeyInt(c, constant.ContextKeyPromptTokens))
			}
			assert.Equal(t, 1, req.calls, "stream and retries should join the prompt once")
		})
	}
}

func TestLongContextChatPrecharge(t *testing.T) {
	saved := ratio_setting.ModelRatio2JSONString()
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(saved)) })
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(ratio_setting.DefaultModelRatio2JSONString()))

	for _, word := range []string{" hello", " world"} {
		text := "hello" + strings.Repeat(word, 20) + strings.Repeat(" hello", 119980)
		c, info, req := chatCountFixture(t, true, text)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Set(common.KeyLongContextCounter, common.NewLongContextCounter(1, time.Second))
		info.UserGroup, info.UsingGroup = "default", "default"
		req.MaxTokens = nil
		constant.CountToken = true
		assert.Equal(t, 120001, service.CountTextToken(text, req.Model))

		meta := req.GetTokenCountMeta()
		counts := requestTokenCounts{request: req}
		prompt, err := counts.estimatePrompt(c, info, meta, true)
		require.NoError(t, err)
		assert.Equal(t, 120009, prompt) // user + 换行 + 正文 + 6 个 Chat 格式 token
		assert.Equal(t, prompt, info.GetEstimatePromptTokens())
		price, err := helper.ModelPriceHelper(c, info, prompt, meta)
		require.NoError(t, err)
		assert.Equal(t, 9000, price.QuotaToPreConsume)
	}
}

func TestChatPromptCountsLazyAndModelScoped(t *testing.T) {
	c, info, req := chatCountFixture(t, false, strings.Repeat(" hello", 100))
	counts := requestTokenCounts{request: req}
	precharge, err := counts.estimatePrompt(c, info, fastTokenCountMetaForPricing(req.GeneralOpenAIRequest), false)
	require.NoError(t, err)
	assert.Zero(t, precharge)
	assert.Zero(t, req.calls)
	first, err := counts.estimateCapacity(c, info)
	require.NoError(t, err)
	retry, err := counts.estimateCapacity(c, info)
	require.NoError(t, err)
	assert.Equal(t, first, retry)
	assert.Equal(t, 1, req.calls)
	assert.Zero(t, info.GetEstimatePromptTokens())

	common.SetContextKey(c, constant.ContextKeyOriginalModel, "claude-3-5-sonnet")
	want, err := service.EstimateChannelCapacityTokens(c, req.GeneralOpenAIRequest.GetTokenCountMeta(), info)
	require.NoError(t, err)
	require.NotEqual(t, first, want)
	got, err := counts.estimateCapacity(c, info)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Equal(t, 2, req.calls)
}

func TestChatPromptCountsMediaRequiresSeparateCapacityEstimate(t *testing.T) {
	c, info, req := chatCountFixture(t, true, []any{
		map[string]any{"type": "text", "text": "hello"},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,eA==", "detail": "low"}},
	})
	counts := requestTokenCounts{request: req}
	precharge, err := counts.estimatePrompt(c, info, fastTokenCountMetaForPricing(req.GeneralOpenAIRequest), false)
	require.NoError(t, err)
	assert.Zero(t, precharge)
	got, err := counts.estimateCapacity(c, info)
	require.NoError(t, err)
	assert.Equal(t, 2, req.calls)
	assert.Equal(t, service.CountTextToken("user\nhello", req.Model)+6+2833, got)
	assert.Equal(t, got, info.GetEstimatePromptTokens())
}

func TestLongContextCountCancellation(t *testing.T) {
	for _, path := range []string{"prompt", "stream fallback", "responses fallback", "TPM"} {
		t.Run(path, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, info, req := chatCountFixture(t, path != "TPM", "text")
				if path == "responses fallback" {
					info.RelayFormat = types.RelayFormatOpenAIResponses
				}
				constant.CountToken = path == "prompt"
				counter := common.NewLongContextCounter(1, time.Second)
				c.Set(common.KeyLongContextCounter, counter)
				release, err := counter.Acquire(t.Context())
				require.NoError(t, err)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
				counts := requestTokenCounts{request: req}
				meta := fastTokenCountMetaForPricing(req.GeneralOpenAIRequest)
				if constant.CountToken {
					meta = req.GetTokenCountMeta()
				}
				done := make(chan error, 1)
				go func() {
					_, countErr := counts.estimatePrompt(c, info, meta, constant.CountToken)
					if countErr == nil && path == "TPM" {
						_, countErr = counts.estimateCapacity(c, info)
					}
					done <- countErr
				}()
				synctest.Wait()
				assert.Empty(t, done)
				cancel()
				err = <-done
				require.ErrorIs(t, err, context.Canceled)
				assert.True(t, types.IsClientCanceledError(promptCountError(c, err)))
				assert.Zero(t, info.GetEstimatePromptTokens())
				release()
				c.Request = c.Request.WithContext(t.Context())
				tokens, err := counts.estimateCapacity(c, info)
				require.NoError(t, err)
				assert.Positive(t, tokens)
			})
		})
	}
}

func TestLongContextCountRelayResponse(t *testing.T) {
	sanitize := operation_setting.GetFingerprintSanitizeSetting()
	previous := *sanitize
	oldCount := constant.CountToken
	t.Cleanup(func() { *sanitize, constant.CountToken = previous, oldCount })
	constant.CountToken = true
	sanitize.Enabled = true
	for _, scenario := range []string{"cancel", "timeout", "sanitized timeout"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sanitize.ErrorBody = scenario == "sanitized timeout"
				counter := common.NewLongContextCounter(1, time.Second)
				release, err := counter.Acquire(t.Context())
				require.NoError(t, err)
				defer release()
				router := gin.New()
				router.POST("/v1/chat/completions", func(c *gin.Context) {
					defer common.CleanupBodyStorage(c)
					c.Set(common.KeyLongContextCounter, counter)
					c.Set(relayFinalErrorLogWrittenKey, true)
					common.SetContextKey(c, constant.ContextKeyOriginalModel, "gpt-4o-mini")
					Relay(c, types.RelayFormatOpenAI)
				})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if scenario == "cancel" {
					cancel()
				}
				body := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hello"}]}`
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
				req.Header.Set("Content-Type", gin.MIMEJSON)
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				if scenario == "cancel" {
					assert.Equal(t, 499, w.Code)
					assert.Empty(t, w.Body.String())
					return
				}
				require.Equal(t, http.StatusServiceUnavailable, w.Code)
				assert.Equal(t, "1", w.Header().Get("Retry-After"))
				var result struct {
					Error types.ClientError `json:"error"`
				}
				require.NoError(t, common.Unmarshal(w.Body.Bytes(), &result))
				assert.Equal(t, "long_context_timeout", result.Error.Code)
				if sanitize.ErrorBody {
					assert.True(t, result.Error.Retryable)
					assert.Equal(t, types.ClientErrorOriginGateway, result.Error.Origin)
				}
			})
		})
	}
}

func TestLongContextCountTimeoutAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, info, req := chatCountFixture(t, true, "text")
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		counter := common.NewLongContextCounter(1, time.Second)
		c.Set(common.KeyLongContextCounter, counter)
		release, err := counter.Acquire(t.Context())
		require.NoError(t, err)
		counts := requestTokenCounts{request: req}
		meta := fastTokenCountMetaForPricing(req.GeneralOpenAIRequest)
		_, err = counts.estimatePrompt(c, info, meta, false)
		require.ErrorIs(t, err, common.ErrLongContextTimeout)
		apiErr := promptCountError(c, err)
		assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
		assert.Equal(t, "1", c.Writer.Header().Get("Retry-After"))
		assert.Equal(t, http.StatusServiceUnavailable, service.BuildClientError(c, apiErr).HTTPStatus)
		release()
		precharge, err := counts.estimatePrompt(c, info, meta, false)
		require.NoError(t, err)
		assert.Zero(t, precharge)
		require.Positive(t, info.GetEstimatePromptTokens())
		// 成功后计数槽已归还；等价的 TPM 检查可在槽被其他请求占用时直接复用。
		release, err = counter.Acquire(t.Context())
		require.NoError(t, err)
		defer release()
		tokens, err := counts.estimateCapacity(c, info)
		require.NoError(t, err)
		assert.Equal(t, info.GetEstimatePromptTokens(), tokens)
	})
}

func BenchmarkChatPromptCounts720K(b *testing.B) {
	text := strings.Repeat(" hello", 120000)
	// Both versions count one stream interruption estimate and two channel attempts.
	for _, mode := range []string{"baseline", "reused"} {
		b.Run(mode, func(b *testing.B) {
			c, info, req := chatCountFixture(b, true, text)
			chat := req.GeneralOpenAIRequest
			want, err := service.EstimateChannelCapacityTokens(c, chat.GetTokenCountMeta(), info)
			require.NoError(b, err)
			b.ReportAllocs()
			b.SetBytes(int64(len(text)))
			var got int
			for b.Loop() {
				meta := fastTokenCountMetaForPricing(chat)
				if mode == "reused" {
					counts := requestTokenCounts{request: chat}
					if _, promptErr := counts.estimatePrompt(c, info, meta, false); promptErr != nil {
						require.NoError(b, promptErr)
					}
					for range 2 {
						got, err = counts.estimateCapacity(c, info)
					}
				} else {
					tokens, _ := service.EstimateRequestToken(c, meta, info)
					info.SetEstimatePromptTokens(tokens)
					service.CountStreamLocalPromptTokens(c, chat, meta, info, false)
					capacityMeta := chat.GetTokenCountMeta()
					for range 2 {
						got, err = service.EstimateChannelCapacityTokens(c, capacityMeta, info)
					}
				}
			}
			require.NoError(b, err)
			require.Equal(b, want, got)
			require.Equal(b, want, info.GetEstimatePromptTokens())
		})
	}
}
