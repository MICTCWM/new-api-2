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
	const id = "chatcmpl-gateway"
	for _, tc := range []struct{ name, data string }{
		{"id first", `{"id":"upstream","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"你好🌍 } ] {"},"finish_reason":null}]}`},
		{"id last", `{"object":"chat.completion.chunk","choices":[{"delta":{"reasoning_content":"想一想","content":null}}],"id":"旧"}`},
		{"missing id", `{"object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`},
		{"inner whitespace", `{
			"choices" : [ { "delta" : {   } , "index" : 0 } ],
			"id" : "" , "object" : "chat.completion.chunk"  }`},
		{"nullable fields", `{"object":"chat.completion.chunk","service_tier":"default","choices":[{"logprobs":null,"delta":{"content":" x " }} ],"usage":null}`},
		{"same id missing fields", `{"id":"chatcmpl-gateway","object":"chat.completion.chunk","system_fingerprint":null,"choices":[{"delta":{"refusal":null}}]}`},
		{"id only", `{"object":"chat.completion.chunk","choices":[{"delta":{"refusal":null},"logprobs":null}],"id":"orig","system_fingerprint":"fp","service_tier":null}`},
		{"normalized", `{"object":"chat.completion.chunk","choices":[{"delta":{"refusal":null},"logprobs":null}],"id":"chatcmpl-gateway","service_tier":null,"system_fingerprint":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := ginJSONContext(t, "/v1/chat/completions", "{}")
			installResponseProtocol(c, types.RelayFormatOpenAI)
			c.Set(gatewayResponseIDContextKey, id)
			want, wantChanged := normalizeOpenAIChatResponseGo(c, tc.data, id)
			got, changed, ok := common.TryNormalizeChatChunk(tc.data, id)
			require.True(t, ok, "expected native edit plan")
			assert.Equal(t, want, got)
			assert.Equal(t, wantChanged, changed)
			got, changed = normalizeOpenAIChatResponse(c, tc.data)
			assert.Equal(t, want, got)
			assert.Equal(t, wantChanged, changed)
		})
	}
}

func TestNormalizeRustChatChunkFallback(t *testing.T) {
	const frame = `{"object":"chat.completion.chunk","choices":[{"delta":{"content":"hi"}}]}`
	for _, tc := range []struct{ name, data string }{
		{"leading whitespace", " " + frame},
		{"trailing whitespace", frame + "\n"},
		{"unknown", `{"object":"chat.completion.chunk","choices":[{"delta":{}}],"extra":true}`},
		{"internal", `{"object":"chat.completion.chunk","choices":[{"delta":{"provider":"private"}}]}`},
		{"duplicate key", `{"object":"chat.completion.chunk","choices":[{"delta":{"content":"a","content":"b"}}]}`},
		{"duplicate id", `{"id":"a","object":"chat.completion.chunk","choices":[{"delta":{}}],"id":"b"}`},
		{"escaped text", `{"object":"chat.completion.chunk","choices":[{"delta":{"content":"a\nb"}}]}`},
		{"multiple choices", `{"object":"chat.completion.chunk","choices":[{"delta":{}},{"delta":{}}]}`},
		{"missing object", `{"choices":[{"delta":{}}]}`},
		{"non stream", `{"object":"chat.completion","choices":[{"message":{"content":"answer"}}]}`},
		{"invalid id type", `{"id":null,"object":"chat.completion.chunk","choices":[{"delta":{}}]}`},
		{"null delta", `{"object":"chat.completion.chunk","choices":[{"delta":null}]}`},
		{"structured logprobs", `{"object":"chat.completion.chunk","choices":[{"delta":{"refusal":"blocked"},"logprobs":{"content":[]}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := ginJSONContext(t, "/v1/chat/completions", "{}")
			id := GetGatewayResponseID(c)
			_, _, ok := common.TryNormalizeChatChunk(tc.data, id)
			require.False(t, ok)
			want, wantChanged := normalizeOpenAIChatResponseGo(c, tc.data, id)
			got, changed := normalizeOpenAIChatResponse(c, tc.data)
			assert.Equal(t, want, got)
			assert.Equal(t, wantChanged, changed)
		})
	}
	for _, data := range []string{frame[:len(frame)-1], frame + `{}`, `{"object":"chat.completion.chunk","choices":[{"delta":{}}],}`} {
		_, _, ok := common.TryNormalizeChatChunk(data, "gateway")
		assert.False(t, ok, data)
		frames, handled := RewriteStreamChunk(nil, data)
		assert.False(t, handled)
		assert.Empty(t, frames)
	}
	for _, id := range []string{`quoted"id`, `back\slash`, "line\nbreak"} {
		c := ginJSONContext(t, "/v1/chat/completions", "{}")
		c.Set(gatewayResponseIDContextKey, id)
		_, _, ok := common.TryNormalizeChatChunk(frame, id)
		require.False(t, ok)
		want, _ := normalizeOpenAIChatResponseGo(c, frame, id)
		got, changed := normalizeOpenAIChatResponse(c, frame)
		assert.True(t, changed)
		assert.Equal(t, want, got)
	}
}
