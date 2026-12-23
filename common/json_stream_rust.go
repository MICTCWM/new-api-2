//go:build rusttoken && cgo

package common

/*
#cgo LDFLAGS: ${SRCDIR}/../rust/token-estimator/target/release/libtoken_estimator.a
#cgo linux LDFLAGS: -ldl -lpthread -lm
#cgo noescape newapi_stream_visibility
#cgo nocallback newapi_stream_visibility
#cgo noescape newapi_chat_delta
#cgo nocallback newapi_chat_delta
#cgo noescape newapi_chat_edits
#cgo nocallback newapi_chat_edits
#include <stddef.h>
#include <stdint.h>
int32_t newapi_stream_visibility(const uint8_t *data, size_t len);
int32_t newapi_chat_delta(const uint8_t *data, size_t len, size_t *spans);
int32_t newapi_chat_edits(const uint8_t *data, size_t len, size_t *spans);
*/
import "C"

import (
	"strings"
	"unsafe"
)

// TryStreamVisibility classifies a JSON frame. If ok is false, use the Go classifier.
func TryStreamVisibility(data string) (content, reasoning, ok bool) {
	if data == "" {
		return false, false, true
	}
	// Rust borrows the immutable string bytes only for this synchronous call.
	flags := C.newapi_stream_visibility((*C.uint8_t)(unsafe.Pointer(unsafe.StringData(data))), C.size_t(len(data)))
	if flags < 0 || flags > 3 {
		return false, false, false
	}
	return flags&1 != 0, flags&2 != 0, true
}

// TryChatDelta returns text slices borrowed from data for a simple chat frame.
func TryChatDelta(data string) ChatDelta {
	if data == "" {
		return ChatDelta{}
	}
	var spans [4]C.size_t
	n := C.size_t(len(data))
	// Rust borrows data read-only and fills the byte offsets synchronously.
	flags := C.newapi_chat_delta((*C.uint8_t)(unsafe.Pointer(unsafe.StringData(data))), n, &spans[0])
	if flags < 0 || flags > 3 ||
		spans[0] > spans[1] || spans[1] > n ||
		spans[2] > spans[3] || spans[3] > n {
		return ChatDelta{}
	}
	return ChatDelta{
		Content:      data[spans[0]:spans[1]],
		Reasoning:    data[spans[2]:spans[3]],
		HasContent:   flags&1 != 0,
		HasReasoning: flags&2 != 0,
		OK:           true,
	}
}

// TryNormalizeChatChunk applies a validated single-choice edit plan. On a miss
// the caller must use the general Go normalizer.
func TryNormalizeChatChunk(data, id string) (result string, changed, ok bool) {
	const (
		missingTier = 1 << iota
		missingFingerprint
		missingLogprobs
		missingRefusal
		emptyDelta
	)
	root := len(data) - 1
	if root <= 0 || data[0] != '{' || data[root] != '}' {
		return data, false, false
	}
	// Match sjson's unescaped string path for gateway IDs.
	for i := 0; i < len(id); i++ {
		if id[i] < ' ' || id[i] > 0x7f || id[i] == '"' || id[i] == '\\' {
			return data, false, false
		}
	}

	var spans [4]C.size_t
	flags := C.newapi_chat_edits((*C.uint8_t)(unsafe.Pointer(unsafe.StringData(data))), C.size_t(len(data)), &spans[0])
	if flags&^(missingTier|missingFingerprint|missingLogprobs|missingRefusal|emptyDelta) != 0 ||
		flags&emptyDelta != 0 && flags&missingRefusal == 0 {
		return data, false, false
	}
	delta, choice := int(spans[2]), int(spans[3])
	if delta <= 0 || delta >= choice || choice >= root || data[delta] != '}' || data[choice] != '}' {
		return data, false, false
	}

	start, end := int(spans[0]), int(spans[1])
	prefix := `"`
	if start == 0 && end == 0 {
		start, end = root, root
		prefix = `,"id":"`
	} else {
		if start <= 0 || end <= start || end > root || end-start < 2 ||
			(start <= choice && end > delta) || data[start] != '"' || data[end-1] != '"' {
			return data, false, false
		}
		if flags == 0 && data[start+1:end-1] == id {
			return data, false, true
		}
	}

	var refusal, logprobs, tier, fingerprint string
	if flags&emptyDelta != 0 {
		refusal = `"refusal":null`
	} else if flags&missingRefusal != 0 {
		refusal = `,"refusal":null`
	}
	if flags&missingLogprobs != 0 {
		logprobs = `,"logprobs":null`
	}
	if flags&missingTier != 0 {
		tier = `,"service_tier":null`
	}
	if flags&missingFingerprint != 0 {
		fingerprint = `,"system_fingerprint":null`
	}

	var b strings.Builder
	size := len(data) - (end - start) + len(prefix) + len(id) + 1
	b.Grow(size + len(refusal) + len(logprobs) + len(tier) + len(fingerprint))
	// The root id can precede or follow choices. Insert a missing id before
	// the other root fields, in the same order as successive sjson calls.
	cursor := 0
	writeID := func() {
		b.WriteString(data[cursor:start])
		b.WriteString(prefix)
		b.WriteString(id)
		b.WriteByte('"')
		cursor = end
	}
	if start < delta {
		writeID()
	}
	b.WriteString(data[cursor:delta])
	b.WriteString(refusal)
	b.WriteString(data[delta:choice])
	b.WriteString(logprobs)
	cursor = choice
	if start > choice {
		writeID()
	}
	b.WriteString(data[cursor:root])
	b.WriteString(tier)
	b.WriteString(fingerprint)
	b.WriteByte('}')
	return b.String(), true, true
}
