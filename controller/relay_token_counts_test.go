package controller

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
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
