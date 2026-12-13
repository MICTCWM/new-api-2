package service

import (
	"strconv"
	"sync"
	"sync/atomic"
)

// upstreamErrorMetric separates mapped errors from errors that fell through to
// the structural fallback. A growing unmapped counter is the signal that an
// upstream introduced a new dialect.
type upstreamErrorMetric struct {
	mapped   atomic.Int64
	unmapped atomic.Int64
}

var upstreamErrorMetrics sync.Map // map[int]*upstreamErrorMetric

func upstreamErrorMetricFor(channelID int) *upstreamErrorMetric {
	if value, ok := upstreamErrorMetrics.Load(channelID); ok {
		return value.(*upstreamErrorMetric)
	}
	metric := &upstreamErrorMetric{}
	actual, _ := upstreamErrorMetrics.LoadOrStore(channelID, metric)
	return actual.(*upstreamErrorMetric)
}

// RecordUpstreamErrorMetric counts a classified upstream failure. mapped=false
// means the error hit the structural fallback branch.
func RecordUpstreamErrorMetric(channelID int, mapped bool) {
	metric := upstreamErrorMetricFor(channelID)
	if mapped {
		metric.mapped.Add(1)
		return
	}
	metric.unmapped.Add(1)
}

// UpstreamErrorMetricsSnapshot returns a stable copy for the admin endpoint.
func UpstreamErrorMetricsSnapshot() map[string]map[string]int64 {
	snapshot := make(map[string]map[string]int64)
	upstreamErrorMetrics.Range(func(key, value any) bool {
		channelID, ok := key.(int)
		if !ok {
			return true
		}
		metric := value.(*upstreamErrorMetric)
		snapshot[strconv.Itoa(channelID)] = map[string]int64{
			"mapped":   metric.mapped.Load(),
			"unmapped": metric.unmapped.Load(),
		}
		return true
	})
	return snapshot
}
