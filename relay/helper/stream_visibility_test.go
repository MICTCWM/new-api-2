package helper

import (
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func originalStreamVisibility(data string) (bool, bool) {
	data = strings.TrimSpace(data)
	if data == "" {
		return false, false
	}
	return classifyStreamPayloadGo(data)
}

func TestStreamVisibilityBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, data         string
		content, reasoning bool
	}{
		{"blank frame", "\t\u3000\n", false, false},
		{"unicode padding", "\u00a0" + `{"THINKING":"计划"}` + "\u3000", false, true},
		{"unicode spaces in strings", `{"text":"\u0085\u2003","reasoning":"\u00a0\u3000"}`, false, false},
		{"type before delta", `{"type":"RESPONSE.REASONING_TEXT.DELTA","DELTA":"plan"}`, false, true},
		{"type after delta", `{"delta":"plan","type":"thinking_delta"}`, false, true},
		{"type key is exact", `{"TYPE":"thinking_delta","delta":"answer"}`, true, false},
		{"type scoped to object", `[{"type":"thinking_delta","child":{"delta":"a"}},{"delta":"b"}]`, true, false},
		{"escaped keys and type", `{"\u0074ype":"th\u0069nking","delt\u0061":"plan","te\u0078t":"ok"}`, true, true},
		{"image event", `{"type":"response.image_generation.partial_image"}`, true, false},
		{"empty collections and wrong types", `{"audio":{},"tool_calls":[],"output":null,"text":["x"],"args":{"x":1}}`, false, false},
		{"nonempty collection", `{"audio":{"data":""}}`, true, false},
		{"overwritten subtree", `{"delta":{"text":"hi","thinking":"plan"},"delt\u0061":{}}`, false, false},
		{"last type wins", `{"type":"tool_use","delta":"plan","type":"reasoning"}`, false, true},
		{"distinct case keys", `{"TEXT":"hi","text":""}`, true, false},
		{"deep arrays", strings.Repeat("[", 256) + `{"summary_text":"plan"}` + strings.Repeat("]", 256), false, true},
		{"invalid UTF-8 in string", `{"thinking":"` + "\xff" + `"}`, false, true},
		{"lone surrogate", `{"reasoning":"\ud800"}`, false, true},
		{"trailing value", `{"thinking":"plan"} {}`, true, false},
		{"truncated after both", `{"text":"hi","thinking":"plan",`, true, false},
		{"numeric overflow", `{"thinking":"plan","score":1e309}`, true, false},
		{"finite extremes", `{"score":1.7976931348623157e308,"tiny":-1e-999}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantContent, wantReasoning := originalStreamVisibility(tc.data)
			require.Equal(t, tc.content, wantContent, "Go content")
			require.Equal(t, tc.reasoning, wantReasoning, "Go reasoning")
			content, reasoning := classifyStreamPayload(tc.data)
			assert.Equal(t, wantContent, content, "content")
			assert.Equal(t, wantReasoning, reasoning, "reasoning")
		})
	}
}

var streamVisibilityFrames = []struct{ name, data string }{
	{"Chat", `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1730000000,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"你好"},"finish_reason":null}]}`},
	{"ChatBoth", `{"choices":[{"index":0,"delta":{"reasoning_content":"plan","content":"answer"}}]}`},
	{"ClaudeReasoning", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me check"}}`},
	{"Responses", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"Hello","sequence_number":4}`},
	{"ResponsesReasoning", `{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","summary_index":0,"delta":"Considering"}`},
	{"Gemini", `{"candidates":[{"content":{"parts":[{"text":"Hello"}],"role":"model"},"index":0}],"modelVersion":"gemini-2.5-flash"}`},
	{"ToolCall", `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":""}}]}}]}`},
	{"Usage", `{"id":"chatcmpl-1","choices":[],"usage":{"prompt_tokens":128,"completion_tokens":42,"total_tokens":170}}`},
}

func benchmarkStreamVisibility(b *testing.B, name, data string, classify func(string) (bool, bool)) {
	b.Run(name, func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(data)))
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				classify(data)
			}
		})
	})
}

func BenchmarkStreamVisibility(b *testing.B) {
	for _, frame := range streamVisibilityFrames {
		benchmarkStreamVisibility(b, frame.name+"/Go", frame.data, originalStreamVisibility)
		if _, _, ok := common.TryStreamVisibility(frame.data); ok {
			benchmarkStreamVisibility(b, frame.name+"/Rust", frame.data, classifyStreamPayload)
		}
	}
}
