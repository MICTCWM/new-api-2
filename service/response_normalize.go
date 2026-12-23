package service

import (
	"fmt"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	responseProtocolContextKey  = "response_protocol"
	gatewayResponseIDContextKey = "gateway_response_id"
)

var gatewayResponseIDMu sync.Mutex

// GetGatewayResponseID returns the gateway-generated chat completion id for the
// current request. The id is generated once per request and reused by every
// streaming chunk and the non-streaming response, independent of upstream ids.
func GetGatewayResponseID(c *gin.Context) string {
	if c == nil {
		return common.NewChatCompletionID()
	}
	if id := c.GetString(gatewayResponseIDContextKey); id != "" {
		return id
	}
	gatewayResponseIDMu.Lock()
	defer gatewayResponseIDMu.Unlock()
	if id := c.GetString(gatewayResponseIDContextKey); id != "" {
		return id
	}
	id := common.NewChatCompletionID()
	c.Set(gatewayResponseIDContextKey, id)
	return id
}

func installResponseProtocol(c *gin.Context, format types.RelayFormat) {
	if c == nil {
		return
	}
	c.Set(responseProtocolContextKey, format)
	// Create the id before any streaming goroutine starts so every chunk sees
	// the same value without writing to gin.Context concurrently.
	_ = GetGatewayResponseID(c)
}

// normalizeOpenAIChatResponse enforces the gateway-owned id and explicit
// nullable standard fields for OpenAI Chat Completions payloads (non-streaming
// responses and streaming chunks) regardless of which upstream channel produced
// them. Existing non-null standard values are preserved; missing keys are
// emitted as explicit JSON null.
func normalizeOpenAIChatResponse(c *gin.Context, data string) (string, bool) {
	if !isOpenAIChatPayload(c, data) {
		return data, false
	}

	id := GetGatewayResponseID(c)
	if result, changed, ok := common.TryNormalizeChatChunk(data, id); ok {
		return result, changed
	}
	return normalizeOpenAIChatResponseGo(c, data, id)
}

func normalizeOpenAIChatResponseGo(c *gin.Context, data, id string) (string, bool) {
	changed := false
	currentID := gjson.Get(data, "id")
	// sjson.Set only edits the first ID, but clients may read the last one.
	rest := data[currentID.Index+len(currentID.Raw):]
	if currentID.Exists() && (strings.Contains(rest, `"id"`) || strings.Contains(rest, `\u`)) {
		data, changed = normalizeRepeatedChatIDs(data, id)
	} else if currentID.Type != gjson.String || currentID.String() != id {
		if updated, err := sjson.Set(data, "id", id); err == nil {
			data = updated
			changed = true
		}
	}

	for _, path := range []string{"service_tier", "system_fingerprint"} {
		data, changed = ensureJSONNullField(data, path, changed)
	}

	object := gjson.Get(data, "object").String()
	isChunk := object == "chat.completion.chunk"
	isCompletion := object == "chat.completion"
	marked, markerOpenAI := openAIProtocolMarker(c)
	choices := gjson.Get(data, "choices")
	if choices.IsArray() {
		index := -1
		choices.ForEach(func(_, choice gjson.Result) bool {
			index++
			base := fmt.Sprintf("choices.%d", index)
			data, changed = ensureJSONNullField(data, base+".logprobs", changed)

			delta := gjson.Get(data, base+".delta")
			message := gjson.Get(data, base+".message")
			isStreamChoice := isChunk || (!isCompletion && (!marked || markerOpenAI) && !message.IsObject())
			if delta.IsObject() {
				data, changed = ensureJSONNullField(data, base+".delta.refusal", changed)
			} else if isStreamChoice && (!delta.Exists() || delta.Type == gjson.Null) {
				if updated, err := sjson.SetRaw(data, base+".delta", `{"refusal":null}`); err == nil {
					data = updated
					changed = true
				}
			}
			if message.IsObject() {
				data, changed = ensureJSONNullField(data, base+".message.refusal", changed)
			} else if isCompletion && (!message.Exists() || message.Type == gjson.Null) {
				if updated, err := sjson.SetRaw(data, base+".message", `{"refusal":null}`); err == nil {
					data = updated
					changed = true
				}
			}
			return true
		})
	}
	return data, changed
}

// Walk only root members: tool calls can carry their own IDs. Replace just
// the value spans so key escapes, whitespace and unrelated fields survive.
func normalizeRepeatedChatIDs(data, id string) (string, bool) {
	var out strings.Builder
	var quoted []byte
	start := 0
	gjson.Parse(data).ForEach(func(key, value gjson.Result) bool {
		if key.Str != "id" || (value.Type == gjson.String && value.Str == id) {
			return true
		}
		if start == 0 {
			quoted, _ = common.Marshal(id)
			out.Grow(len(data))
		}
		out.WriteString(data[start:value.Index])
		out.Write(quoted)
		start = value.Index + len(value.Raw)
		return true
	})
	if start == 0 {
		return data, false
	}
	out.WriteString(data[start:])
	return out.String(), true
}

func ensureJSONNullField(data, path string, changed bool) (string, bool) {
	if gjson.Get(data, path).Exists() {
		return data, changed
	}
	updated, err := sjson.SetRaw(data, path, "null")
	if err != nil {
		return data, changed
	}
	return updated, true
}

func openAIProtocolMarker(c *gin.Context) (marked bool, openAI bool) {
	if c == nil {
		return false, false
	}
	value, ok := c.Get(responseProtocolContextKey)
	if !ok {
		return false, false
	}
	format, ok := value.(types.RelayFormat)
	if !ok {
		return false, false
	}
	return true, format == types.RelayFormatOpenAI
}

func isOpenAIChatPayload(c *gin.Context, data string) bool {
	// An escaped choices key still needs the same request ID on fallback.
	if !strings.Contains(data, `"choices"`) && (!strings.Contains(data, `\u`) || !gjson.Get(data, "choices").Exists()) {
		return false
	}
	marked, markerOpenAI := openAIProtocolMarker(c)
	if marked && !markerOpenAI {
		return false
	}

	object := gjson.Get(data, "object").String()
	switch object {
	case "chat.completion", "chat.completion.chunk":
		return true
	case "text_completion", "text_completion.chunk":
		return false
	}

	choices := gjson.Get(data, "choices")
	if !choices.IsArray() {
		return false
	}
	legacyTextOnly := false
	if choices.Get("#").Int() > 0 {
		matched := false
		choices.ForEach(func(_, choice gjson.Result) bool {
			if choice.Get("delta").Exists() || choice.Get("message").Exists() {
				matched = true
				return false
			}
			if choice.Get("text").Exists() {
				legacyTextOnly = true
			}
			return true
		})
		if matched {
			return true
		}
	}
	if legacyTextOnly {
		return false
	}
	if object != "" && !markerOpenAI {
		return false
	}
	// OpenAI chat chunks from compatible upstreams sometimes omit object (or
	// are usage-only with choices: []). Keep native Responses/Gemini/Claude
	// shapes untouched.
	if gjson.Get(data, "output").Exists() || gjson.Get(data, "candidates").Exists() {
		return false
	}
	if value := gjson.Get(data, "type"); value.Type == gjson.String {
		return false
	}
	return object == "" || markerOpenAI
}
