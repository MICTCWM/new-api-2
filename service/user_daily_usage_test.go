package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestUserDailyUsageAverageOutputTokens(t *testing.T) {
	const userId = 990001
	observeUserDailyUsage(userId, 2000, 500)
	observeUserDailyUsage(userId, 2000, 100)
	// 零输出但有输入的请求也计入请求数，避免均值虚高。
	observeUserDailyUsage(userId, 100, 0)

	require.Equal(t, 200, GetUserDailyUsageAverageOutputTokens(userId))
}

func TestUserDailyUsageAverageOutputTokensResetsNextDay(t *testing.T) {
	const userId = 990002
	observeUserDailyUsage(userId, 1000, 200)

	value, ok := userDailyUsageStore.Load(userId)
	require.True(t, ok)
	entry := value.(*userDailyUsageEntry)
	entry.mu.Lock()
	entry.day = time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	entry.mu.Unlock()

	require.Zero(t, GetUserDailyUsageAverageOutputTokens(userId))

	observeUserDailyUsage(userId, 200, 40)
	require.Equal(t, 40, GetUserDailyUsageAverageOutputTokens(userId))
}
