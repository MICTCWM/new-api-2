package service

import (
	"regexp"
	"strings"
)

var (
	requestIdPairPattern = regexp.MustCompile(`(?i)request[ _-]?id\s*[:=]\s*[0-9a-z][0-9a-z-]{7,}`)
	uuidPattern          = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	longHexPattern       = regexp.MustCompile(`[0-9a-fA-F]{32,}`)
)

// NormalizeErrorText replaces upstream request identifiers embedded in free
// text with the gateway request id. It only applies to error text; model output
// must never pass through this function.
func NormalizeErrorText(text string, requestID string) string {
	if text == "" {
		return text
	}
	replacement := strings.TrimSpace(requestID)
	if replacement == "" {
		replacement = "redacted"
	}
	text = requestIdPairPattern.ReplaceAllString(text, "request id: "+replacement)
	text = uuidPattern.ReplaceAllString(text, replacement)
	text = longHexPattern.ReplaceAllString(text, replacement)
	return text
}
