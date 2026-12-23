//go:build rusttoken && cgo

package service

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeRustChatChunkMatchesGo(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	installResponseProtocol(c, types.RelayFormatOpenAI)
	id := GetGatewayResponseID(c)
	for _, tc := range []struct{ name, data string }{
		{"id first", `{"id":"upstream","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"你好🌍 } ] {"},"finish_reason":null}]}`},
		{"id last", `{"object":"chat.completion.chunk","choices":[{"delta":{"reasoning_content":"想一想","content":null}}],"id":"旧"}`},
		{"missing id", `{"object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`},
		{"inner whitespace", `{
			"choices" : [ { "delta" : {   } , "index" : 0 } ],
			"id" : "" , "object" : "chat.completion.chunk"  }`},
		{"nullable fields", `{"object":"chat.completion.chunk","service_tier":"default","choices":[{"logprobs":null,"delta":{"content":" x " }} ],"usage":null}`},
		{"reasoning aliases", `{"object":"chat.completion.chunk","choices":[{"delta":{"content":"provider","reasoning":"alt","reasoning_content":"想"}}]}`},
		{"same id missing fields", `{"id":"` + id + `","object":"chat.completion.chunk","system_fingerprint":null,"choices":[{"delta":{"refusal":null}}]}`},
		{"id only", `{"object":"chat.completion.chunk","choices":[{"delta":{"refusal":null},"logprobs":null}],"id":"orig","system_fingerprint":"fp","service_tier":null}`},
		{"normalized", `{"object":"chat.completion.chunk","choices":[{"delta":{"refusal":null},"logprobs":null}],"id":"` + id + `","service_tier":null,"system_fingerprint":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, wantChanged := normalizeOpenAIChatResponseGo(c, tc.data, id)
			got, changed, ok := common.TryNormalizeChatChunk(tc.data, id)
			require.True(t, ok, "expected native edit plan")
			assert.Equal(t, want, got)
			assert.Equal(t, wantChanged, changed)
			assertStreamFilters(t, c, tc.data, want, "")
		})
	}
}

func TestRustChatEditsRejectInternalFields(t *testing.T) {
	// A native hit skips the Go key walk. Check the union of its deny lists
	// against all three object boundaries and the allowed scalar types.
	const prefix = `{"object":"chat.completion.chunk","choices":[{`
	for _, key := range internalResponseKeyLiterals {
		for _, value := range []string{`null`, `1`, `"private"`} {
			field := string(key) + `:` + value
			for _, data := range []string{
				prefix + `"delta":{}}],` + field + `}`,
				prefix + `"delta":{},` + field + `}]}`,
				prefix + `"delta":{` + field + `}}]}`,
			} {
				_, _, ok := common.TryNormalizeChatChunk(data, "gateway")
				assert.False(t, ok, "unsafe edit plan for %s", data)
			}
		}
	}
}

func TestNormalizeRustChatChunkFallback(t *testing.T) {
	c := ginJSONContext(t, "/v1/chat/completions", "{}")
	installResponseProtocol(c, types.RelayFormatOpenAI)
	id := GetGatewayResponseID(c)
	const prefix = `{"object":"chat.completion.chunk","choices":[`
	const frame = prefix + `{"delta":{"content":"hi"}}]}`
	const hi = prefix + `{"delta":{"content":"hi","refusal":null},"logprobs":null}]`
	const empty = `{"delta":{"refusal":null},"logprobs":null}`
	const usage = `,"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}`
	const nulls = `,"service_tier":null,"system_fingerprint":null}`
	suffix := `,"id":"` + id + `"` + nulls
	for _, tc := range []struct{ name, data, want string }{
		{"leading whitespace", " " + frame, hi + suffix},
		{"trailing whitespace", frame + "\n", hi + suffix},
		{"unknown", prefix + `{"delta":{}}],"extra":true}`, prefix + empty + `],"extra":true` + suffix},
		{"internal", prefix + `{"delta":{"content":"hi","provider":"private"}}]}`, hi + suffix},
		{"usage", prefix + `{"delta":{}}]` + usage + `}`, prefix + empty + `]` + usage + suffix},
		{"escaped choices", `{"object":"chat.completion.chunk","cho\u0069ces":[{"delta":{}}]}`, `{"object":"chat.completion.chunk","cho\u0069ces":[` + empty + `]` + suffix},
		{"duplicate key", prefix + `{"delta":{"content":"a","content":"b"}}]}`, prefix + `{"delta":{"content":"a","content":"b","refusal":null},"logprobs":null}]` + suffix},
		{"duplicate id", prefix + `{"delta":{}}],"id":"a","id":"b"}`, prefix + empty + `],"id":"` + id + `"` + suffix},
		{"escaped text", prefix + `{"delta":{"content":"a\nb"}}]}`, prefix + `{"delta":{"content":"a\nb","refusal":null},"logprobs":null}]` + suffix},
		{"multiple choices", prefix + `{"delta":{}},{"delta":{}}]}`, prefix + empty + `,` + empty + `]` + suffix},
		{"missing object", `{"choices":[{"delta":{}}]}`, `{"choices":[` + empty + `]` + suffix},
		{"non stream", `{"object":"chat.completion","choices":[{"message":{"content":"answer"}}]}`, `{"object":"chat.completion","choices":[{"message":{"content":"answer","refusal":null},"logprobs":null}]` + suffix},
		{"invalid id type", prefix + `{"delta":{}}],"id":null}`, prefix + empty + `]` + suffix},
		{"null delta", prefix + `{"delta":null}]}`, prefix + empty + `]` + suffix},
		{"structured logprobs", prefix + `{"delta":{"refusal":"blocked"},"logprobs":{"content":[]}}]}`, prefix + `{"delta":{"refusal":"blocked"},"logprobs":{"content":[]}}]` + suffix},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, ok := common.TryNormalizeChatChunk(tc.data, id)
			require.False(t, ok)
			assertStreamFilters(t, c, tc.data, tc.want, "")
		})
	}
	for _, data := range []string{frame[:len(frame)-1], frame + `{}`, `{"object":"chat.completion.chunk","choices":[{"delta":{}}],}`} {
		_, _, ok := common.TryNormalizeChatChunk(data, id)
		assert.False(t, ok, data)
		assertStreamFilters(t, c, data, data, "")
	}
	for _, unsafeID := range []string{`quoted"id`, `back\slash`, "line\nbreak"} {
		_, _, ok := common.TryNormalizeChatChunk(frame, unsafeID)
		require.False(t, ok)
		quoted, err := common.Marshal(unsafeID)
		require.NoError(t, err)
		c.Set(gatewayResponseIDContextKey, unsafeID)
		want := hi + `,"id":` + string(quoted) + nulls
		assertStreamFilters(t, c, frame, want, "")
	}
}
