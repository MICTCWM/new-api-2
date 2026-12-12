package service

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
)

// 进程内按用户、按本地自然日聚合的用量统计。
// 仅用于流中断时的估算计费（当天平均缓存率、平均每请求输出 token），
// 与实时连接面板一致按节点内存统计，不写库、不写消费日志。

type userDailyUsageCounters struct {
	Requests     int64
	PromptTokens int64
	CachedTokens int64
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
func observeUserDailyUsage(userId, promptTokens, cachedTokens, completionTokens int) {
	if userId <= 0 || (promptTokens <= 0 && cachedTokens <= 0 && completionTokens <= 0) {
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
	entry.counters.PromptTokens += int64(promptTokens)
	entry.counters.CachedTokens += int64(cachedTokens)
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

// GetUserDailyUsageAverages 返回用户当天 token 加权的缓存率与平均每请求输出 token。
// 当天无样本时返回 (0, 0)。
func GetUserDailyUsageAverages(userId int) (cacheRate float64, avgOutputTokens int) {
	value, ok := userDailyUsageStore.Load(userId)
	if !ok {
		return 0, 0
	}
	entry := value.(*userDailyUsageEntry)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.day != currentUsageDay() || entry.counters.Requests <= 0 {
		return 0, 0
	}
	counters := entry.counters
	// 缓存率按 token 加权：当天总缓存 token / 总输入 token。
	if counters.PromptTokens > 0 {
		cacheRate = float64(counters.CachedTokens) / float64(counters.PromptTokens)
		if cacheRate < 0 {
			cacheRate = 0
		} else if cacheRate > 1 {
			cacheRate = 1
		}
	}
	avgOutputTokens = common.QuotaRound(float64(counters.OutputTokens) / float64(counters.Requests))
	return cacheRate, avgOutputTokens
}
