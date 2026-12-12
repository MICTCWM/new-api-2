package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestUserDailyUsageAverages(t *testing.T) {
	const userId = 990001
	observeUserDailyUsage(userId, 1000, 400, 500)
	observeUserDailyUsage(userId, 1000, 100, 100)

	cacheRate, avgOutputTokens := GetUserDailyUsageAverages(userId)
	require.InDelta(t, 0.25, cacheRate, 1e-9)
	require.Equal(t, 300, avgOutputTokens)
}

func TestUserDailyUsageAveragesResetsNextDay(t *testing.T) {
	const userId = 990002
	observeUserDailyUsage(userId, 1000, 500, 200)

	value, ok := userDailyUsageStore.Load(userId)
	require.True(t, ok)
	entry := value.(*userDailyUsageEntry)
	entry.mu.Lock()
	entry.day = time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	entry.mu.Unlock()

	cacheRate, avgOutputTokens := GetUserDailyUsageAverages(userId)
	require.Zero(t, cacheRate)
	require.Zero(t, avgOutputTokens)

	observeUserDailyUsage(userId, 200, 50, 40)
	cacheRate, avgOutputTokens = GetUserDailyUsageAverages(userId)
	require.InDelta(t, 0.25, cacheRate, 1e-9)
	require.Equal(t, 40, avgOutputTokens)
}
