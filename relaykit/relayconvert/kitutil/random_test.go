package kitutil

import (
	"regexp"
	"strings"
	"testing"
)

func TestNewChatCompletionIDFormatAndUniqueness(t *testing.T) {
	pattern := regexp.MustCompile(`^chatcmpl-[A-Za-z0-9]{24}$`)
	seen := make(map[string]struct{}, 1000)
	for i := 0; i < 1000; i++ {
		id := NewChatCompletionID()
		if !pattern.MatchString(id) {
			t.Fatalf("unexpected id format: %q", id)
		}
		suffix := strings.TrimPrefix(id, "chatcmpl-")
		if !strings.ContainsAny(suffix, lowerAlphanumericChars) ||
			!strings.ContainsAny(suffix, upperAlphanumericChars) ||
			!strings.ContainsAny(suffix, digitAlphanumericChars) {
			t.Fatalf("id suffix must mix lower, upper and digits: %q", id)
		}
		if strings.Contains(suffix, "-") {
			t.Fatalf("id suffix must not contain hyphens: %q", id)
		}
		if _, ok := seen[id]; ok {
			t.Fatalf("duplicate id generated: %q", id)
		}
		seen[id] = struct{}{}
	}
}

func TestNewRandomAlphanumericLength(t *testing.T) {
	for _, length := range []int{0, 1, 2, 3, 24, 48} {
		got := NewRandomAlphanumeric(length)
		if len(got) != length {
			t.Fatalf("length %d: got %q (len %d)", length, got, len(got))
		}
	}
}
