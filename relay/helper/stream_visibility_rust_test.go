//go:build rusttoken && cgo

package helper

import (
	"fmt"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRustStreamVisibilityMatchesGo(t *testing.T) {
	for _, frame := range streamVisibilityFrames {
		t.Run(frame.name, func(t *testing.T) {
			wantContent, wantReasoning := originalStreamVisibility(frame.data)
			content, reasoning, ok := common.TryStreamVisibility(frame.data)
			require.True(t, ok, "expected native classification without Go fallback")
			assert.Equal(t, wantContent, content, "content")
			assert.Equal(t, wantReasoning, reasoning, "reasoning")
		})
	}
}

const (
	logprobsFrame     = `{"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"Hi"},"logprobs":{"content":[{"token":"Hi","logprob":-0.125,"bytes":[72,105],"top_logprobs":[]}]},"finish_reason":null}]}`
	duplicateKeyFrame = `{"choices":[{"index":0,"delta":{"content":"ignored","reasoning_content":"plan","content":""}}]}`
)

func TestRustStreamVisibilityFallback(t *testing.T) {
	var wide strings.Builder
	wide.WriteByte('{')
	for i := range 100 {
		fmt.Fprintf(&wide, `"field%d":null,`, i)
	}
	wide.WriteString(`"thinking":"plan"}`)

	for _, frame := range []struct{ name, data string }{
		{"DuplicateKey", duplicateKeyFrame},
		{"EscapedKey", `{"reasoning_\u0063ontent":"plan"}`},
		{"Logprobs", logprobsFrame},
		{"Float", `{"score":0.5,"thinking":"plan"}`},
		{"IntegerOverflow", `{"count":18446744073709551616,"thinking":"plan"}`},
		{"FloatOverflow", `{"thinking":"plan","score":1e309}`},
		{"InvalidUTF8", `{"thinking":"` + "\xff" + `"}`},
		{"LoneSurrogate", `{"reasoning":"\ud800"}`},
		{"TrailingJSON", `{"text":"hi","thinking":"plan"} {}`},
		{"WideObject", wide.String()},
		{"DeepObject", strings.Repeat(`{"child":`, 64) + `{"thinking":"plan"}` + strings.Repeat(`}`, 64)},
	} {
		t.Run(frame.name, func(t *testing.T) {
			_, _, ok := common.TryStreamVisibility(frame.data)
			require.False(t, ok, "expected Go fallback")
			wantContent, wantReasoning := originalStreamVisibility(frame.data)
			content, reasoning := classifyStreamPayload(frame.data)
			assert.Equal(t, wantContent, content, "content")
			assert.Equal(t, wantReasoning, reasoning, "reasoning")
		})
	}
}

func TestRustChatDeltaMatchesGo(t *testing.T) {
	for _, tc := range []struct{ name, delta string }{
		{"content", `{"content":"hello"}`},
		{"empty", `{"content":"","reasoning_content":""}`},
		{"whitespace", `{"content":"   ","reasoning":"　"}`},
		{"utf8", `{"reasoning_content":"计划","content":" 你好🌍 "}`},
		{"preferred", `{"reasoning_content":"preferred","reasoning":"other"}`},
		{"preferred empty but visible", `{"reasoning":"visible","reasoning_content":""}`},
		{"preferred null", `{"reasoning_content":null,"reasoning":"plan"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1730000000,"model":"gpt-4o","choices":[{"index":0,"delta":` + tc.delta + `,"finish_reason":null}]}`
			var resp dto.ChatCompletionsStreamResponse
			require.NoError(t, common.UnmarshalJsonStr(data, &resp))
			require.Len(t, resp.Choices, 1)
			want := resp.Choices[0].Delta
			content, reasoning := originalStreamVisibility(data)
			got := common.TryChatDelta(data)
			require.True(t, got.OK, "expected native chat delta")
			assert.Equal(t, want.GetContentString(), got.Content)
			assert.Equal(t, want.GetReasoningContent(), got.Reasoning)
			assert.Equal(t, content, got.HasContent)
			assert.Equal(t, reasoning, got.HasReasoning)
		})
	}
}

func TestRustChatDeltaFallback(t *testing.T) {
	for _, tc := range []struct{ name, data string }{
		{"truncated", `{"choices":[{"delta":{"content":"x"}}]`},
		{"escaped text", `{"choices":[{"delta":{"content":"a\nb"}}]}`},
		{"tool", `{"choices":[{"delta":{"content":"x","tool_calls":[{"function":{"name":"lookup"}}]}}]}`},
		{"multiple choices", `{"choices":[{"delta":{"content":"a"}},{"delta":{"content":"b"}}]}`},
		{"usage", `{"choices":[{"delta":{"content":"x"}}],"usage":{"completion_tokens":1}}`},
		{"duplicate key", duplicateKeyFrame},
		{"wrong content type", `{"choices":[{"delta":{"content":42}}]}`},
		{"wrong index type", `{"choices":[{"index":"0","delta":{"content":"x"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Zero(t, common.TryChatDelta(tc.data))
		})
	}
}

func TestRustChatStreamScannerHandler_PairsDeltasAfterVisibility(t *testing.T) {
	frames := []string{
		`{"choices":[{"index":0,"delta":{"content":"a","reasoning_content":"plan"}}]}`,
		`{"choices":[{"index":0,"delta":{"content":"b"}}]}`,
		duplicateKeyFrame,
		`{"choices":[{"index":0,"delta":{"reasoning":"继续"}}]}`,
	}
	body := "data: " + strings.Join(frames, "\n\ndata: ") + "\n\ndata: [DONE]\n\n"
	c, resp, info := setupStreamTest(t, strings.NewReader(body))
	info.RelayMode, info.RelayFormat = relayconstant.RelayModeChatCompletions, types.RelayFormatOpenAI
	info.DisablePing = true
	var received []string
	var deltas []common.ChatDelta
	err := ChatStreamScannerHandler(c, resp, info, func(data string, delta common.ChatDelta, _ *StreamResult) {
		received = append(received, data)
		deltas = append(deltas, delta)
	})
	require.Nil(t, err)
	assert.Equal(t, frames, received)
	assert.Equal(t, []common.ChatDelta{
		{Content: "a", Reasoning: "plan", HasContent: true, HasReasoning: true, OK: true},
		{Content: "b", HasContent: true, OK: true},
		{},
		{Reasoning: "继续", HasReasoning: true, OK: true},
	}, deltas)
	assert.True(t, info.StreamStatus.HasContentDelta())
	assert.True(t, info.StreamStatus.HasReasoningDelta())
	assert.Equal(t, len(frames), info.ReceivedResponseCount)
	assert.Equal(t, relaycommon.StreamEndReasonDone, info.StreamStatus.EndReason)
}

func BenchmarkStreamVisibilityFallback(b *testing.B) {
	for _, frame := range []struct{ name, data string }{
		{"Logprobs", logprobsFrame},
		{"DuplicateKey", duplicateKeyFrame},
	} {
		_, _, ok := common.TryStreamVisibility(frame.data)
		require.False(b, ok, "%s must trigger Go fallback", frame.name)
		benchmarkStreamVisibility(b, frame.name+"/Go", frame.data, originalStreamVisibility)
		benchmarkStreamVisibility(b, frame.name+"/RustFallback", frame.data, classifyStreamPayload)
	}
}
