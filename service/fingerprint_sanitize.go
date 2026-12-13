package service

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
)

// allowedUpstreamHeaders is the only set of upstream response headers copied to
// clients once the whitelist is enabled. Everything else is dropped by default.
// X-Request-Id is not listed on purpose: the gateway emits its own id and the
// upstream value must never reach the client.
var allowedUpstreamHeaders = map[string]struct{}{
	"content-type":      {},
	"content-length":    {},
	"transfer-encoding": {},
	"retry-after":       {},
}

// fingerprintResponseHeaders are actively purged right before the gateway
// writes a response. They either carry the gateway build identity or the
// upstream trace identity.
var fingerprintResponseHeaders = []string{
	"X-New-Api-Version",
	"X-Oneapi-Request-Id",
	"X-Upstream-Request-Id",
	"X-Trace-Id",
	"Traceparent",
	"X-Cloud-Trace-Context",
	"Via",
	"Alt-Svc",
	"Server",
}

var fingerprintResponseHeaderPrefixes = []string{
	"X-Envoy-",
	"X-Vod-",
}

var allowedMediaHeaders = map[string]struct{}{
	"content-range": {},
	"accept-ranges": {},
}

// IsUpstreamMediaHeaderAllowed covers range headers needed by media playback.
// They are scoped to the media proxy and do not widen the global whitelist.
func IsUpstreamMediaHeaderAllowed(name string) bool {
	_, ok := allowedMediaHeaders[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// FingerprintSanitizeApplies reports whether the rollout scope covers the
// current request. Channel selection happens before relay handlers run, so the
// channel scope is evaluated against the selected channel id when present.
func FingerprintSanitizeApplies(c *gin.Context) bool {
	setting := operation_setting.GetFingerprintSanitizeSetting()
	if setting == nil || !setting.Enabled {
		return false
	}
	// Before channel selection there is no channel/group to scope on; the
	// master switch alone decides so pre-routing failures are still sanitized.
	channelID := c.GetInt("channel_id")
	if channelID > 0 && !operation_setting.FingerprintSanitizeAppliesToChannel(channelID) {
		return false
	}
	group := c.GetString("group")
	if group == "" {
		group = c.GetString("user_group")
	}
	if group != "" && !operation_setting.FingerprintSanitizeAppliesToGroup(group) {
		return false
	}
	return true
}

func FingerprintHeaderWhitelistEnabled() bool {
	setting := operation_setting.GetFingerprintSanitizeSetting()
	return setting != nil && setting.Enabled && setting.HeaderWhitelist
}

func FingerprintErrorBodyEnabled() bool {
	setting := operation_setting.GetFingerprintSanitizeSetting()
	return setting != nil && setting.Enabled && setting.ErrorBody
}

func FingerprintLogRedactionEnabled() bool {
	setting := operation_setting.GetFingerprintSanitizeSetting()
	return setting != nil && setting.Enabled && setting.LogRedaction
}

// IsUpstreamHeaderAllowed applies the response header whitelist. It is used by
// ShouldCopyUpstreamHeader and by the codex SSE header copy path.
func IsUpstreamHeaderAllowed(name string) bool {
	_, ok := allowedUpstreamHeaders[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// PurgeFingerprintResponseHeaders removes gateway/upstream identity headers
// from the response writer. It must be called before any byte is written.
func PurgeFingerprintResponseHeaders(header http.Header) {
	if header == nil {
		return
	}
	for _, name := range fingerprintResponseHeaders {
		header.Del(name)
	}
	for name := range header {
		lower := strings.ToLower(name)
		for _, prefix := range fingerprintResponseHeaderPrefixes {
			if strings.HasPrefix(lower, strings.ToLower(prefix)) {
				header.Del(name)
				break
			}
		}
	}
}
