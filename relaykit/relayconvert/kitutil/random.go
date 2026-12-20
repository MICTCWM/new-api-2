package kitutil

import (
	"crypto/rand"
	"sync/atomic"
	"time"
)

const (
	chatCompletionIDPrefix       = "chatcmpl-"
	chatCompletionIDRandomLength = 24
	lowerAlphanumericChars       = "abcdefghijklmnopqrstuvwxyz"
	upperAlphanumericChars       = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	digitAlphanumericChars       = "0123456789"
	alphanumericChars            = lowerAlphanumericChars + upperAlphanumericChars + digitAlphanumericChars
)

// NewChatCompletionID returns a gateway-generated OpenAI chat completion id:
// "chatcmpl-" followed by exactly 24 mixed-case alphanumeric characters.
// The suffix always contains at least one lowercase letter, one uppercase
// letter and one digit, and never contains hyphens, timestamps or channel ids.
func NewChatCompletionID() string {
	return chatCompletionIDPrefix + NewRandomAlphanumeric(chatCompletionIDRandomLength)
}

// NewRandomAlphanumeric returns length random mixed-case alphanumeric
// characters. For length >= 3 the result is guaranteed to contain at least one
// lowercase letter, one uppercase letter and one digit.
func NewRandomAlphanumeric(length int) string {
	if length <= 0 {
		return ""
	}
	if length < 3 {
		return string(randomFromCharset(length, alphanumericChars))
	}

	out := make([]byte, 0, length)
	out = append(out, randomFromCharset(1, lowerAlphanumericChars)[0])
	out = append(out, randomFromCharset(1, upperAlphanumericChars)[0])
	out = append(out, randomFromCharset(1, digitAlphanumericChars)[0])
	out = append(out, randomFromCharset(length-3, alphanumericChars)...)
	shuffleBytes(out)
	return string(out)
}

var randomFallbackCounter atomic.Uint64

func randomFromCharset(length int, charset string) []byte {
	if length <= 0 {
		return nil
	}
	out := make([]byte, length)
	buf := make([]byte, length*2)
	filled := 0
	// Rejection sampling keeps the distribution uniform over the charset.
	limit := byte(256 - (256 % len(charset)))
	for filled < length {
		if _, err := rand.Read(buf); err == nil {
			for _, b := range buf {
				if b >= limit {
					continue
				}
				out[filled] = charset[int(b)%len(charset)]
				filled++
				if filled == length {
					break
				}
			}
			continue
		}
		// crypto/rand failures are practically impossible; keep the ID shape
		// valid with a PRNG fallback instead of returning an empty id.
		for filled < length {
			out[filled] = charset[fallbackUint64()%uint64(len(charset))]
			filled++
		}
	}
	return out
}

func shuffleBytes(data []byte) {
	if len(data) < 2 {
		return
	}
	var randomBytes [1]byte
	for i := len(data) - 1; i > 0; i-- {
		if _, err := rand.Read(randomBytes[:]); err == nil {
			j := int(randomBytes[0]) % (i + 1)
			data[i], data[j] = data[j], data[i]
		} else {
			j := int(fallbackUint64() % uint64(i+1))
			data[i], data[j] = data[j], data[i]
		}
	}
}

func fallbackUint64() uint64 {
	seed := randomFallbackCounter.Add(0x9e3779b97f4a7c15) ^ uint64(time.Now().UnixNano())
	seed ^= seed >> 30
	seed *= 0xbf58476d1ce4e5b9
	seed ^= seed >> 27
	seed *= 0x94d049bb133111eb
	seed ^= seed >> 31
	return seed
}
