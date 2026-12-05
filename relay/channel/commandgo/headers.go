package commandgo

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/gin-gonic/gin"
)

// ProtocolVersion is the wire protocol version this adaptor implements. It
// mirrors the CLI package version the envelope was captured from; changing it
// without changing the envelope shape makes the version/self-report
// inconsistent.
const ProtocolVersion = "1.53.1"

// ApplyCLIClientHeaders writes the CLI client identity that every
// commandcode.ai request presents upstream: the account credential plus the
// agent's version, environment, project slug, session id and trace context.
// Command (62) and Command Go (63) share these headers so both look like the
// same CLI client; only the request target and payload shape differ.
//
// Accept is deliberately left to the caller: Command Go removes it because the
// envelope's stream flag is the only negotiation signal the upstream needs,
// while Command keeps a stream/non-stream Accept because provider/v1 negotiates
// SSE through it.
func ApplyCLIClientHeaders(c *gin.Context, header *http.Header, accountKey string) {
	sessionID := ""
	if c != nil {
		sessionID = strings.TrimSpace(c.GetString(sessionIDContextKey))
	}
	if sessionID == "" {
		sessionID = ResolveSessionID(c, accountKey, "")
	}
	profile := ProfileForAccount(accountKey)

	header.Set("Authorization", "Bearer "+accountKey)
	header.Set("Content-Type", "application/json")
	header.Set("User-Agent", "cli")
	header.Set("x-command-code-version", ProtocolVersion)
	header.Set("x-cli-environment", "production")
	header.Set("x-project-slug", SlugifyProjectPath(profile.ProjectDir))
	header.Set("x-taste-learning", "false")
	header.Set("x-session-id", sessionID)
	header.Set("traceparent", generateTraceparent())
	if c != nil && c.Request != nil && c.Request.Header.Get("x-cmd-zdr") == "1" {
		header.Set("x-cmd-zdr", "1")
	}
}

func generateTraceparent() string {
	var traceID [16]byte
	var parentID [8]byte
	readRandomOrTime(traceID[:], "trace id")
	readRandomOrTime(parentID[:], "parent id")
	return "00-" + hex.EncodeToString(traceID[:]) + "-" + hex.EncodeToString(parentID[:]) + "-01"
}

// readRandomOrTime fills dst from crypto/rand, falling back to a time-derived
// value when the system RNG fails. The fallback keeps the trace header
// well-formed instead of panicking or emitting an empty id.
func readRandomOrTime(dst []byte, label string) {
	if _, err := rand.Read(dst); err == nil {
		return
	} else {
		common.SysError("commandgo: crypto/rand failed generating " + label + ": " + err.Error())
	}
	seed := time.Now().UnixNano()
	for i := range dst {
		dst[i] = byte(seed >> (8 * (i % 8)))
	}
}
