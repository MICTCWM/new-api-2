package middleware

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModelRedisRateLimitUsesUTCRegardlessOfLocalTimezone(t *testing.T) {
	redisServer, redisClient := useRateLimitMiniRedis(t)
	previousLocation := time.Local
	time.Local = time.FixedZone("test-utc-plus-eight", 8*60*60)
	t.Cleanup(func() { time.Local = previousLocation })

	ctx := context.Background()
	recordKey := "rateLimit:model-utc-record"
	recordRedisRequest(ctx, redisClient, recordKey, 2)
	recorded, err := redisClient.LIndex(ctx, recordKey, 0).Result()
	require.NoError(t, err)
	recordedAt, err := time.Parse(modelRateLimitTimeFormat, recorded)
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now().UTC(), recordedAt, 2*time.Second)

	checkKey := "rateLimit:model-utc-check"
	withinWindow := time.Now().UTC().Add(-30 * time.Second).Format(modelRateLimitTimeFormat)
	_, err = redisServer.Push(checkKey, withinWindow, withinWindow)
	require.NoError(t, err)
	allowed, err := checkRedisRateLimit(ctx, redisClient, checkKey, 2, 60)
	require.NoError(t, err)
	assert.False(t, allowed, "an existing UTC timestamp inside the window must remain limited on a non-UTC host")
}

// The middleware shares its limiter across routers and repeated test runs.
var memoryModelTestUser atomic.Int64

func memoryModelTestRouter(total, success int, downstream gin.HandlerFunc) *gin.Engine {
	userID := int(memoryModelTestUser.Add(1))
	router := gin.New()
	router.GET("/model", func(c *gin.Context) { c.Set("id", userID) }, memoryRateLimitHandler(60, total, success), downstream)
	return router
}

func TestModelMemoryRateLimitMixedResponses(t *testing.T) {
	for _, tc := range []struct {
		name           string
		total, success int
		statuses, want []int
	}{
		{"only successes count", 0, 2, []int{500, 302, 400, 204, 200}, []int{500, 302, 400, 204, 429}},
		{"failures consume total", 2, 2, []int{500, 400, 200}, []int{500, 400, 429}},
		{"zero success limit", 2, 0, []int{200, 200, 200}, []int{200, 200, 429}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var status int
			router := memoryModelTestRouter(tc.total, tc.success, func(c *gin.Context) { c.Status(status) })
			var got []int
			for _, status = range tc.statuses {
				got = append(got, performRateLimitRequest(router, "/model", "").Code)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestModelMemoryRateLimitConcurrentReservations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var entered atomic.Int32
		router := memoryModelTestRouter(0, 2, func(c *gin.Context) {
			index := entered.Add(1)
			<-release
			if index == 1 {
				c.Status(http.StatusBadGateway)
				return
			}
			c.Status(http.StatusNoContent)
		})
		responses := make(chan int, 3)
		for range 3 {
			go func() { responses <- performRateLimitRequest(router, "/model", "").Code }()
		}
		synctest.Wait()
		assert.Equal(t, int32(2), entered.Load())
		assert.Len(t, responses, 1, "the excess request must be rejected while both slots are occupied")
		close(release)
		synctest.Wait()
		require.Len(t, responses, 3)
		assert.ElementsMatch(t, []int{204, 502, 429}, []int{<-responses, <-responses, <-responses})
		assert.Equal(t, http.StatusNoContent, performRateLimitRequest(router, "/model", "").Code)
		assert.Equal(t, http.StatusTooManyRequests, performRateLimitRequest(router, "/model", "").Code)
	})
}

func TestModelMemoryRateLimitReleasesSlotOnPanic(t *testing.T) {
	first := true
	router := memoryModelTestRouter(0, 1, func(c *gin.Context) {
		if first {
			first = false
			panic("downstream failure")
		}
		c.Status(http.StatusNoContent)
	})
	require.Panics(t, func() { performRateLimitRequest(router, "/model", "") })
	assert.Equal(t, http.StatusNoContent, performRateLimitRequest(router, "/model", "").Code)
}
