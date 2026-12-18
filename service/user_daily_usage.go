package service

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
)

// 进程内按用户、按本地自然日聚合的用量统计。
// 仅用于流中断时的估算计费（当天平均每请求输出 token），
// 与实时连接面板一致按节点内存统计，不写库、不写消费日志。

type userDailyUsageCounters struct {
	Requests     int64
	OutputTokens int64
}

type userDailyUsageEntry struct {
	mu       sync.Mutex
	day      string
	counters userDailyUsageCounters
}

var (
	userDailyUsageStore        sync.Map // key: userId(int) -> *userDailyUsageEntry
	userDailyUsageObserveCount atomic.Uint64
)

const userDailyUsagePruneInterval = 1024

func currentUsageDay() string {
	return time.Now().Format("2006-01-02")
}

// observeUserDailyUsage 记录一次正常结算的用量样本，跨自然日时自动清零重计。
// totalTokens 仅用于过滤全零样本（保留零输出但有输入的请求，避免均值虚高）。
func observeUserDailyUsage(userId, totalTokens, completionTokens int) {
	if userId <= 0 || (totalTokens <= 0 && completionTokens <= 0) {
		return
	}
	value, _ := userDailyUsageStore.LoadOrStore(userId, &userDailyUsageEntry{})
	entry := value.(*userDailyUsageEntry)

	entry.mu.Lock()
	day := currentUsageDay()
	if entry.day != day {
		entry.day = day
		entry.counters = userDailyUsageCounters{}
	}
	entry.counters.Requests++
	entry.counters.OutputTokens += int64(completionTokens)
	entry.mu.Unlock()

	// 机会式清理：每千次写入扫描一次，删除非当天条目，避免内存长期增长。
	if userDailyUsageObserveCount.Add(1)%userDailyUsagePruneInterval == 0 {
		pruneStaleUserDailyUsage()
	}
}

func pruneStaleUserDailyUsage() {
	today := currentUsageDay()
	userDailyUsageStore.Range(func(key, value any) bool {
		entry := value.(*userDailyUsageEntry)
		entry.mu.Lock()
		stale := entry.day != today
		entry.mu.Unlock()
		if stale {
			userDailyUsageStore.Delete(key)
		}
		return true
	})
}

// GetUserDailyUsageAverageOutputTokens 返回用户当天平均每请求输出 token。
// 当天无样本时返回 0。
func GetUserDailyUsageAverageOutputTokens(userId int) int {
	value, ok := userDailyUsageStore.Load(userId)
	if !ok {
		return 0
	}
	entry := value.(*userDailyUsageEntry)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.day != currentUsageDay() || entry.counters.Requests <= 0 {
		return 0
	}
	return common.QuotaRound(float64(entry.counters.OutputTokens) / float64(entry.counters.Requests))
}
