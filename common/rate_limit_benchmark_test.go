package common

import (
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
)

func BenchmarkInMemoryRateLimiter(b *testing.B) {
	for _, tc := range []struct {
		name   string
		keys   int
		reject bool
	}{
		{"ManyKeys/Admit", 1024, false},
		{"ManyKeys/Reject", 1024, true},
		{"HotKey/Admit", 1, false},
		{"HotKey/Reject", 1, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			const parallelism = 4
			workers := parallelism * runtime.GOMAXPROCS(0)
			var l InMemoryRateLimiter
			l.Init(RateLimitKeyExpirationDuration)
			// Each worker can contribute at most one partial round of keys.
			limit := b.N/tc.keys + workers
			keys := make([]string, tc.keys)
			for i := range keys {
				keys[i] = "user:" + strconv.Itoa(i)
				if tc.reject {
					limit = 1
					l.Request(keys[i], limit, 60)
				}
			}
			var worker atomic.Int64
			b.SetParallelism(parallelism)
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				i := int(worker.Add(1)-1) * len(keys) / workers
				for pb.Next() {
					l.Request(keys[i], limit, 60)
					i++
					if i == len(keys) {
						i = 0
					}
				}
			})
		})
	}
}
