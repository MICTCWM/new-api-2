package middleware

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

// SystemPerformanceCheck gates relay requests on system health.
//
// Memory and disk exhaustion are still hard failures: queueing cannot create
// memory, and letting requests pile up while the process is out of heap only
// turns a clean 503 into an OOM kill. CPU pressure is different — it is
// transient, so it is handled by the admission gate, which parks requests in a
// bounded waiting room and lets them through as capacity frees up. The relay
// path therefore no longer answers 503 with "system_cpu_overloaded".
//
// The middleware must run after token authentication so the gate can apply the
// per-user slot cap; see router.SetRelayRouter.
func SystemPerformanceCheck() gin.HandlerFunc {
	return systemPerformanceCheck(instanceLongContextGate())
}

func systemPerformanceCheck(gate *longContextGate) gin.HandlerFunc {
	return func(c *gin.Context) {
		config := common.GetPerformanceMonitorConfig()
		if !config.Enabled {
			c.Next()
			return
		}

		status := common.GetSystemStatus()

		if config.MemoryThreshold > 0 && int(status.MemoryUsage) > config.MemoryThreshold {
			writeSystemOverload(c, types.NewErrorWithStatusCode(
				fmt.Errorf("system memory overloaded (current: %.1f%%, threshold: %d%%)", status.MemoryUsage, config.MemoryThreshold),
				"system_memory_overloaded", http.StatusServiceUnavailable))
			return
		}

		if config.DiskThreshold > 0 && int(status.DiskUsage) > config.DiskThreshold {
			writeSystemOverload(c, types.NewErrorWithStatusCode(
				fmt.Errorf("system disk overloaded (current: %.1f%%, threshold: %d%%)", status.DiskUsage, config.DiskThreshold),
				"system_disk_overloaded", http.StatusServiceUnavailable))
			return
		}

		if gate != nil && config.AdmissionEnabled && c.Request.Body != nil && isOpenAIContextJSON(c) {
			r := &longContextReservation{gate: gate, body: c.Request.Body}
			defer r.release(c)
			if err := r.admit(c); err != nil {
				if err == context.Canceled {
					err = r.readError(c.Request.Context(), err)
				}
				r.release(c)
				abortLongContext(c, err)
				return
			}
			c.Set(longContextKey, r)
			c.Next()
			return
		}

		release, err := common.AcquireRelaySlot(c.Request.Context(), c.GetInt("id"))
		if err != nil {
			// The client went away while waiting; there is nobody to answer.
			c.Abort()
			return
		}
		defer release()

		c.Next()
	}
}

// writeSystemOverload renders a system-level failure using the error shape the
// caller expects (Claude clients get the Anthropic envelope, everyone else the
// OpenAI one).
func writeSystemOverload(c *gin.Context, err *types.NewAPIError) {
	if strings.HasPrefix(c.Request.URL.Path, "/v1/messages") {
		c.JSON(err.StatusCode, gin.H{"error": err.ToClaudeError()})
	} else {
		c.JSON(err.StatusCode, gin.H{"error": err.ToOpenAIError()})
	}
	c.Abort()
}
