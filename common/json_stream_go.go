//go:build !rusttoken || !cgo

package common

// TryStreamVisibility leaves classification to Go when the native scanner is unavailable.
func TryStreamVisibility(data string) (content, reasoning, ok bool) {
	return false, false, false
}

// TryChatDelta leaves parsing to Go when the native scanner is unavailable.
func TryChatDelta(data string) ChatDelta {
	return ChatDelta{}
}

// TryNormalizeChatChunk leaves normalization to Go without the native scanner.
func TryNormalizeChatChunk(data, id string) (result string, changed, ok bool) {
	return data, false, false
}
