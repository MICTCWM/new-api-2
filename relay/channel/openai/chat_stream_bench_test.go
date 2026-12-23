//go:build linux

package openai

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

const chatBenchModel = "gpt-4o-mini"

func chatStreamReplay(b *testing.B, scenario string) []byte {
	mixed := scenario == "Mixed"
	prefix := `data: {"id":"chatcmpl-upstream","object":"chat.completion.chunk","created":1710000000,"model":"` + chatBenchModel + `",`
	if scenario == "Nullable" {
		prefix += `"system_fingerprint":null,"service_tier":null,`
	}
	prefix += `"choices":`
	choice := prefix + `[{"index":0,"delta":%s,"finish_reason":%s}]}` + "\n\n"
	var body bytes.Buffer
	fmt.Fprintf(&body, choice, `{"role":"assistant","content":""}`, "null")
	parts := []string{"The", " next", " step", " is", " to", " check", " the", " result", ". "}
	if mixed {
		parts = []string{"先", "检查", "输入", "，", "再", "输出", ` "result"`, ": ", "OK。\n"}
	}
	for i := range 108 {
		field := "content"
		if mixed && i < 27 {
			field = "reasoning_content"
		}
		delta, err := common.Marshal(map[string]string{field: parts[i%len(parts)]})
		require.NoError(b, err)
		fmt.Fprintf(&body, choice, delta, "null")
	}
	fmt.Fprintf(&body, choice, `{}`, `"stop"`)
	body.WriteString(prefix + `[],"usage":{"prompt_tokens":32,"completion_tokens":108,"total_tokens":140}}` + "\n\ndata: [DONE]\n\n")
	return body.Bytes()
}

func chatStreamCPUTime(b *testing.B) int64 {
	var usage unix.Rusage
	require.NoError(b, unix.Getrusage(unix.RUSAGE_SELF, &usage))
	return usage.Utime.Nano() + usage.Stime.Nano()
}

func forwardChatReplay(b *testing.B, engine *gin.Engine, body []byte, i int) time.Duration {
	start := time.Now()
	out := httptest.NewRecorder()
	out.Body.Grow(2 * len(body))
	c := gin.CreateTestContextOnly(out, engine)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	info := &relaycommon.RelayInfo{
		RequestId:          "chat-bench-" + strconv.Itoa(i),
		StartTime:          start,
		ChannelMeta:        &relaycommon.ChannelMeta{UpstreamModelName: chatBenchModel},
		OriginModelName:    chatBenchModel,
		RelayMode:          relayconstant.RelayModeChatCompletions,
		RelayFormat:        types.RelayFormatOpenAI,
		IsStream:           true,
		ShouldIncludeUsage: true,
		DisablePing:        true,
	}
	c.Set(common.RequestIdKey, info.RequestId)
	service.InstallResponseRewriter(c, info)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
	usage, err := OaiStreamHandler(c, info, resp)
	duration := time.Since(start)
	if !assert.Nil(b, err) || !assert.NotNil(b, usage) {
		return duration
	}
	assert.Equal(b, [3]int{32, 108, 140}, [3]int{usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens})
	assert.Equal(b, 111, info.ReceivedResponseCount)
	data := out.Body.Bytes()
	assert.True(b, out.Flushed)
	assert.Equal(b, 112, bytes.Count(data, []byte("data: ")))
	assert.True(b, bytes.HasSuffix(data, []byte("data: [DONE]\n\n")))
	if i == 0 {
		assert.Equal(b, http.StatusOK, out.Code)
		assert.Equal(b, 111, bytes.Count(data, []byte(service.GetGatewayResponseID(c))))
		assert.Equal(b, "text/event-stream", out.Header().Get("Content-Type"))
		assert.Contains(b, out.Body.String(), `"total_tokens":140`)
		assert.Equal(b, 111, bytes.Count(data, []byte(`"system_fingerprint":null`)))
		assert.Equal(b, 111, bytes.Count(data, []byte(`"service_tier":null`)))
		for _, field := range []string{`"content":`, `"reasoning_content":`, `"finish_reason":"stop"`} {
			assert.Equal(b, bytes.Count(body, []byte(field)), bytes.Count(data, []byte(field)), field)
		}
	}
	return duration
}

func BenchmarkOaiStreamHandler(b *testing.B) {
	oldWriter, oldTimeout := gin.DefaultWriter, constant.StreamingTimeout
	gin.DefaultWriter = io.Discard
	constant.StreamingTimeout = 30
	b.Cleanup(func() {
		gin.DefaultWriter = oldWriter
		constant.StreamingTimeout = oldTimeout
	})
	engine := gin.New()
	for _, name := range []string{"Text", "Mixed", "Nullable"} {
		b.Run(name, func(b *testing.B) {
			body := chatStreamReplay(b, name)
			latency := make([]time.Duration, b.N)
			var next atomic.Int64
			var workers sync.WaitGroup
			b.ReportAllocs()
			b.ResetTimer()
			startCPU := chatStreamCPUTime(b)
			for range 16 {
				workers.Go(func() {
					for {
						i := int(next.Add(1)) - 1
						if i >= b.N {
							return
						}
						latency[i] = forwardChatReplay(b, engine, body, i)
					}
				})
			}
			workers.Wait()
			cpu := chatStreamCPUTime(b) - startCPU
			b.StopTimer()
			slices.Sort(latency)
			b.ReportMetric(float64(cpu)/float64(b.N), "cpu-ns/stream")
			b.ReportMetric(float64(latency[b.N-1-b.N/20]), "p95-ns/stream")
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "streams/s")
		})
	}
}
