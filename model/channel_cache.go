package model

import (
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
)

var group2model2channels map[string]map[string][]int // enabled channel
var channelsIDM map[int]*Channel                     // all channels include disabled
// channel2advancedCustomConfig caches parsed Advanced Custom (type 58) configs so
// path-aware selection avoids re-parsing JSON per request. Refreshed on full sync.
var channel2advancedCustomConfig map[int]*dto.AdvancedCustomConfig

// fallbackChannelIDSet caches the set of channel IDs referenced by any channel's
// fallback_sequence (i.e. the fallback channel marking set), refreshed on full sync.
var fallbackChannelIDSet map[int]struct{}
var channelSyncLock sync.RWMutex

// fallbackSetTTL bounds how often the fallback marking set is recomputed from the
// database when the memory cache is disabled, so each relay request does not trigger
// a full-table scan. fallbackSetDB holds the last successfully loaded set; on a
// database failure the previous value is retained instead of falling back to empty.
var (
	fallbackSetTTL        = 20 * time.Second
	fallbackSetLastLoaded time.Time
	fallbackSetDB         map[int]struct{}
)

// buildFallbackChannelIDSet derives the fallback marking set from the given
// channels. Channel IDs referenced by any channel's fallback_sequence are kept,
// even if they no longer exist.
func buildFallbackChannelIDSet(channels []*Channel) map[int]struct{} {
	set := make(map[int]struct{})
	for _, channel := range channels {
		for _, id := range channel.GetFallbackSequenceIDs() {
			set[id] = struct{}{}
		}
	}
	return set
}

// refreshFallbackChannelIDSet recomputes the fallback marking set directly from
// the database. It returns the freshly built set or an error when the query fails.
// Used when the memory cache is disabled, where the result is cached with a TTL.
func refreshFallbackChannelIDSet() (map[int]struct{}, error) {
	var channels []*Channel
	if err := DB.Model(&Channel{}).Where("fallback_sequence != ?", "").Find(&channels).Error; err != nil {
		return nil, err
	}
	return buildFallbackChannelIDSet(channels), nil
}

// loadFallbackChannelIDSet returns the fallback marking set for DB mode, applying
// a TTL cache so per-request selection does not rescan the whole table every time.
// On a failed reload the most recently loaded set is reused rather than empty.
func loadFallbackChannelIDSet() map[int]struct{} {
	channelSyncLock.RLock()
	if fallbackSetDB != nil && time.Since(fallbackSetLastLoaded) < fallbackSetTTL {
		set := fallbackSetDB
		channelSyncLock.RUnlock()
		return set
	}
	channelSyncLock.RUnlock()

	set, err := refreshFallbackChannelIDSet()

	channelSyncLock.Lock()
	defer channelSyncLock.Unlock()
	if err != nil {
		// DB reload failed: retain the last good value; only default to empty the
		// very first time. Refresh the loaded timestamp to avoid thrashing on every
		// request while the database is unavailable.
		if fallbackSetDB == nil {
			fallbackSetDB = map[int]struct{}{}
		}
		fallbackSetLastLoaded = time.Now()
		return fallbackSetDB
	}
	fallbackSetDB = set
	fallbackSetLastLoaded = time.Now()
	return fallbackSetDB
}

// GetFallbackChannelIDSet returns the set of channel IDs referenced by any
// channel's fallback_sequence. With the memory cache enabled it returns the
// cached set; otherwise it scans the database live but cached with a short TTL.
func GetFallbackChannelIDSet() map[int]struct{} {
	if !common.MemoryCacheEnabled {
		return loadFallbackChannelIDSet()
	}
	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()
	return fallbackChannelIDSet
}

// IsFallbackChannel reports whether channelID is referenced by any channel's
// fallback_sequence (i.e. it is a fallback channel).
func IsFallbackChannel(channelID int) bool {
	_, ok := GetFallbackChannelIDSet()[channelID]
	return ok
}

func InitChannelCache() {
	initCol()
	if !common.MemoryCacheEnabled {
		// The DB-backed selector still uses a short-lived fallback marking set.
		// Refresh it here as part of the normal channel sync so edits to
		// fallback_sequence take effect immediately instead of waiting for the
		// TTL to expire.
		if DB == nil {
			common.SysError("failed to refresh fallback channel set: main database is not initialized")
		} else if set, err := refreshFallbackChannelIDSet(); err != nil {
			common.SysError(fmt.Sprintf("failed to refresh fallback channel set: %v", err))
		} else {
			channelSyncLock.Lock()
			fallbackSetDB = set
			fallbackSetLastLoaded = time.Now()
			channelSyncLock.Unlock()
		}
		InvalidatePricingCache()
		return
	}
	newChannelId2channel := make(map[int]*Channel)
	newChannel2advancedCustomConfig := make(map[int]*dto.AdvancedCustomConfig)
	var channels []*Channel
	DB.Find(&channels)
	for _, channel := range channels {
		newChannelId2channel[channel.Id] = channel
		if channel.Type == constant.ChannelTypeAdvancedCustom {
			if config := readAdvancedCustomConfig(channel.OtherSettings); config != nil {
				newChannel2advancedCustomConfig[channel.Id] = config
			}
		}
	}
	var abilities []*Ability
	DB.Find(&abilities)
	groups := make(map[string]bool)
	for _, ability := range abilities {
		groups[ability.Group] = true
	}
	newGroup2model2channels := make(map[string]map[string][]int)
	for group := range groups {
		newGroup2model2channels[group] = make(map[string][]int)
	}
	for _, channel := range channels {
		if channel.Status != common.ChannelStatusEnabled {
			continue // skip disabled channels
		}
		groups := strings.Split(channel.Group, ",")
		for _, group := range groups {
			models := strings.Split(channel.Models, ",")
			for _, model := range models {
				if _, ok := newGroup2model2channels[group][model]; !ok {
					newGroup2model2channels[group][model] = make([]int, 0)
				}
				newGroup2model2channels[group][model] = append(newGroup2model2channels[group][model], channel.Id)
			}
		}
	}

	// sort by priority
	for group, model2channels := range newGroup2model2channels {
		for model, channels := range model2channels {
			sort.Slice(channels, func(i, j int) bool {
				return newChannelId2channel[channels[i]].GetPriority() > newChannelId2channel[channels[j]].GetPriority()
			})
			newGroup2model2channels[group][model] = channels
		}
	}

	channelSyncLock.Lock()
	group2model2channels = newGroup2model2channels
	//channelsIDM = newChannelId2channel
	for i, channel := range newChannelId2channel {
		if channel.ChannelInfo.IsMultiKey {
			channel.Keys = channel.GetKeys()
			if channel.ChannelInfo.MultiKeyMode == constant.MultiKeyModePolling {
				if oldChannel, ok := channelsIDM[i]; ok {
					// 存在旧的渠道，如果是多key且轮询，保留轮询索引信息
					if oldChannel.ChannelInfo.IsMultiKey && oldChannel.ChannelInfo.MultiKeyMode == constant.MultiKeyModePolling {
						channel.ChannelInfo.MultiKeyPollingIndex = oldChannel.ChannelInfo.MultiKeyPollingIndex
					}
				}
			}
		}
	}
	channelsIDM = newChannelId2channel
	channel2advancedCustomConfig = newChannel2advancedCustomConfig
	fallbackChannelIDSet = buildFallbackChannelIDSet(channels)
	channelSyncLock.Unlock()
	// Lock ordering: InvalidatePricingCache acquires updatePricingLock, and
	// GetPricing (holding updatePricingLock) nests channelSyncLock.RLock via
	// loadPricingAdvancedCustomConfigs. channelSyncLock MUST be released before
	// invalidating the pricing cache, otherwise the reversed order deadlocks.
	InvalidatePricingCache()
	common.SysLog("channels synced from database")
}

func SyncChannelCache(frequency int) {
	for {
		time.Sleep(time.Duration(frequency) * time.Second)
		common.SysLog("syncing channels from database")
		InitChannelCache()
	}
}

func GetRandomSatisfiedChannel(group string, model string, retry int, requestPath string) (*Channel, error) {
	return getRandomSatisfiedChannel(group, model, retry, requestPath, nil, false)
}

func GetRandomSatisfiedChannelWithAttempted(group string, model string, retry int, requestPath string, attempted map[int]struct{}) (*Channel, error) {
	return getRandomSatisfiedChannel(group, model, retry, requestPath, attempted, false)
}

// GetRandomSatisfiedOrdinaryChannel selects a channel while excluding the
// provider-specific OpenCode and Command channel types. This is used only
// after a fixed code-provider model has no eligible provider channel left.
func GetRandomSatisfiedOrdinaryChannel(group string, model string, retry int, requestPath string) (*Channel, error) {
	return getRandomSatisfiedChannel(group, model, retry, requestPath, nil, true)
}

func GetRandomSatisfiedOrdinaryChannelWithAttempted(group string, model string, retry int, requestPath string, attempted map[int]struct{}) (*Channel, error) {
	return getRandomSatisfiedChannel(group, model, retry, requestPath, attempted, true)
}

func getRandomSatisfiedChannel(group string, model string, retry int, requestPath string, attempted map[int]struct{}, excludeCodeProviders bool) (*Channel, error) {
	// if memory cache is disabled, get channel directly from database
	if !common.MemoryCacheEnabled {
		if excludeCodeProviders {
			return GetOrdinaryChannelWithAttempted(group, model, retry, requestPath, attempted)
		}
		return GetChannelWithAttempted(group, model, retry, requestPath, attempted)
	}

	// Re-read the live index after I/O, including exact matches before a
	// normalized fallback. Only new or reconfigured candidates need more I/O.
	checks := make(channelRouteChecks)
	for round := 0; ; round++ {
		channelSyncLock.RLock()
		channels, pending, err := checks.candidatesLocked(group2model2channels[group][model], model, requestPath, attempted, excludeCodeProviders)
		if err == nil && len(channels) == 0 && len(pending) == 0 {
			if normalized := ratio_setting.FormatMatchingModelName(model); normalized != model {
				channels, pending, err = checks.candidatesLocked(group2model2channels[group][normalized], model, requestPath, attempted, excludeCodeProviders)
			}
		}
		if err != nil || (len(channels) == 0 && len(pending) == 0) {
			channelSyncLock.RUnlock()
			return nil, err
		}
		if len(pending) == 0 {
			defer channelSyncLock.RUnlock()
			return chooseCachedChannel(channels, retry, group, model)
		}
		channelSyncLock.RUnlock()

		// Allow both lookup passes plus a refresh, but bound churn during edits.
		if round >= 4 {
			return nil, errors.New("channel cache changed repeatedly during selection")
		}
		if err := checks.loadAvailability(pending, group); err != nil {
			return nil, err
		}
	}
}

func chooseCachedChannel(channels []*Channel, retry int, group, model string) (*Channel, error) {
	if len(channels) == 1 {
		return channels[0], nil
	}

	uniquePriorities := make(map[int]bool)
	for _, channel := range channels {
		uniquePriorities[int(channel.GetPriority())] = true
	}
	var sortedUniquePriorities []int
	for priority := range uniquePriorities {
		sortedUniquePriorities = append(sortedUniquePriorities, priority)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(sortedUniquePriorities)))

	if retry >= len(uniquePriorities) {
		retry = len(uniquePriorities) - 1
	}
	targetPriority := int64(sortedUniquePriorities[retry])

	// get the priority for the given retry number
	var sumWeight = 0
	var targetChannels []*Channel
	for _, channel := range channels {
		if channel.GetPriority() == targetPriority {
			sumWeight += channel.GetWeight()
			targetChannels = append(targetChannels, channel)
		}
	}

	if len(targetChannels) == 0 {
		return nil, errors.New(fmt.Sprintf("no channel found, group: %s, model: %s, priority: %d", group, model, targetPriority))
	}

	// smoothing factor and adjustment
	smoothingFactor := 1
	smoothingAdjustment := 0

	if sumWeight == 0 {
		// when all channels have weight 0, set sumWeight to the number of channels and set smoothing adjustment to 100
		// each channel's effective weight = 100
		sumWeight = len(targetChannels) * 100
		smoothingAdjustment = 100
	} else if sumWeight/len(targetChannels) < 10 {
		// when the average weight is less than 10, set smoothing factor to 100
		smoothingFactor = 100
	}

	// Calculate the total weight of all channels up to endIdx
	totalWeight := sumWeight * smoothingFactor

	// Generate a random value in the range [0, totalWeight)
	randomWeight := rand.Intn(totalWeight)

	// Find a channel based on its weight
	for _, channel := range targetChannels {
		randomWeight -= channel.GetWeight()*smoothingFactor + smoothingAdjustment
		if randomWeight < 0 {
			return channel, nil
		}
	}
	// return null if no channel is not found
	return nil, errors.New("channel not found")
}

func isCodeProviderChannelType(channelType int) bool {
	return channelType == constant.ChannelTypeOpencode || channelType == constant.ChannelTypeCommand || channelType == constant.ChannelTypeCommandGo
}

// GetOtherSettings repairs malformed JSON by saving the channel. Routing is
// read-only and only needs these fields, even for large Advanced Custom configs.
type channelRoutingSettings struct {
	ChannelConcurrencyLimit int      `json:"channel_concurrency_limit"`
	ChannelRPMLimit         int      `json:"channel_rpm_limit"`
	SpeedProtectionEnabled  bool     `json:"speed_protection_enabled"`
	SpeedProtectionGroups   []string `json:"speed_protection_groups"`
}

func readChannelRoutingSettings(raw string) channelRoutingSettings {
	if raw == "" || raw == "{}" {
		return channelRoutingSettings{}
	}
	var settings channelRoutingSettings
	_ = common.UnmarshalJsonStr(raw, &settings)
	return settings
}

// filterChannelIDsByFallback removes fallback channels (channel IDs referenced
// by any channel's fallback_sequence) from the candidate pool. fallbackSet must
// be an already-computed set; internal callers that already hold channelSyncLock
// pass the cached set directly to avoid a nested read lock.
func filterChannelIDsByFallback(channelIDs []int, fallbackSet map[int]struct{}) []int {
	if len(channelIDs) == 0 || len(fallbackSet) == 0 {
		return channelIDs
	}
	filtered := make([]int, 0, len(channelIDs))
	for _, channelID := range channelIDs {
		if _, ok := fallbackSet[channelID]; !ok {
			filtered = append(filtered, channelID)
		}
	}
	return filtered
}

// source is an identity token for detecting cache replacements. Never read
// through it outside channelSyncLock; loadAvailability uses only value copies.
type channelRouteCheck struct {
	source      *Channel
	channelType int
	groups      string
	settings    string
	limit       int
	protected   bool
	blocked     bool
}

type channelRouteChecks map[int]channelRouteCheck

func (checks channelRouteChecks) candidatesLocked(ids []int, model, requestPath string, attempted map[int]struct{}, excludeCodeProviders bool) (ready []*Channel, pending []int, err error) {
	for _, id := range filterChannelIDsByFallback(ids, fallbackChannelIDSet) {
		if _, tried := attempted[id]; tried {
			continue
		}
		channel := channelsIDM[id]
		if channel == nil {
			return nil, nil, fmt.Errorf("数据库一致性错误，渠道# %d 不存在，请联系管理员修复", id)
		}
		// Multi-key status is also written under the polling lock. Its enabled
		// membership is published here by CacheUpdateChannelStatus.
		if !channel.ChannelInfo.IsMultiKey && channel.Status != common.ChannelStatusEnabled {
			continue
		}
		if excludeCodeProviders && isCodeProviderChannelType(channel.Type) {
			continue
		}
		if requestPath != "" && channel.Type == constant.ChannelTypeAdvancedCustom {
			config := channel2advancedCustomConfig[id]
			if config == nil || !config.SupportsPathForModel(requestPath, model) {
				continue
			}
		}
		if raw := channel.OtherSettings; raw != "" && raw != "{}" {
			check := checks[id]
			if check.source != channel || check.channelType != channel.Type || check.groups != channel.Group || check.settings != raw {
				checks[id] = channelRouteCheck{source: channel, channelType: channel.Type, groups: channel.Group, settings: raw}
				pending = append(pending, id)
				continue
			}
			if check.blocked {
				continue
			}
		}
		ready = append(ready, channel)
	}
	return ready, pending, nil
}

// Stay below SQLite's legacy 999 bind limit, including the group and flags.
const channelRouteBatchSize = 500

func (checks channelRouteChecks) loadAvailability(pending []int, group string) error {
	var limited []int
	checkSpeed := DB != nil && strings.TrimSpace(group) != ""
	for _, id := range pending {
		check := checks[id]
		settings := readChannelRoutingSettings(check.settings)
		if !isCodeProviderChannelType(check.channelType) {
			check.limit = settings.concurrencyLimit()
		}
		if check.limit > 0 {
			if id <= 0 {
				return errors.New("channel is missing")
			}
			limited = append(limited, id)
		}
		check.protected = checkSpeed && settings.protectsGroup(check.groups, group)
		checks[id] = check
	}
	for batch := range slices.Chunk(limited, channelRouteBatchSize) {
		counts, err := channelConcurrencyCounts(batch)
		if err != nil {
			return err
		}
		for _, count := range counts {
			check := checks[count.ChannelID]
			check.blocked = maxChannelConcurrency(count.ConcurrencyCount) >= check.limit
			checks[count.ChannelID] = check
		}
	}

	protected := pending[:0]
	for _, id := range pending {
		if check := checks[id]; check.protected && !check.blocked {
			protected = append(protected, id)
		}
	}
	for batch := range slices.Chunk(protected, channelRouteBatchSize) {
		kicked, err := kickedSpeedProtectionIDs(batch, group)
		if err != nil {
			return err
		}
		for _, id := range kicked {
			check := checks[id]
			check.blocked = true
			checks[id] = check
		}
	}
	return nil
}

func readAdvancedCustomConfig(raw string) *dto.AdvancedCustomConfig {
	var settings dto.ChannelOtherSettings
	if raw != "" {
		_ = common.UnmarshalJsonStr(raw, &settings)
	}
	return settings.AdvancedCustom
}

func ChannelSupportsRequestPath(channel *Channel, requestPath string, model string) bool {
	if channel == nil {
		return false
	}
	if channel.Type != constant.ChannelTypeAdvancedCustom || requestPath == "" {
		return true
	}
	config := readAdvancedCustomConfig(channel.OtherSettings)
	return config != nil && config.SupportsPathForModel(requestPath, model)
}

func CodeProviderChannelHasCapacity(channel *Channel, modelName string, now int64, checkRPM bool) (bool, error) {
	if channel == nil {
		return false, nil
	}
	if channel.Type != constant.ChannelTypeOpencode && channel.Type != constant.ChannelTypeCommand && channel.Type != constant.ChannelTypeCommandGo {
		return true, nil
	}
	if !channelSupportsCodeProviderModel(channel, modelName) {
		return false, nil
	}
	if channel.Type == constant.ChannelTypeOpencode {
		if checkRPM {
			available, err := OpencodeChannelHasCapacityForModel(channel, modelName, now)
			if !available && err == nil {
				err = ReconcileCodeProviderQuotaChannel(channel.Id, now)
			}
			return available, err
		}
		available, err := OpencodeChannelHasQuotaCapacityForModel(channel, modelName, now)
		if !available && err == nil {
			err = ReconcileCodeProviderQuotaChannel(channel.Id, now)
		}
		return available, err
	}
	// Command Go (63) is always pool-served and Command (62) becomes pool-served
	// once accounts are imported. Pool-served channels are excluded from
	// Command channel-level quota: only concurrency is enforced, because the
	// upstream quota belongs to the individual pool accounts.
	if ChannelUsesCommandAccountPool(channel) {
		if checkRPM {
			return CommandGoChannelHasConcurrencyCapacity(channel, now)
		}
		return true, nil
	}
	if checkRPM {
		available, err := CommandChannelHasCapacityForModel(channel, modelName, now)
		if !available && err == nil {
			err = ReconcileCodeProviderQuotaChannel(channel.Id, now)
		}
		return available, err
	}
	available, err := CommandChannelHasQuotaCapacityForModel(channel, modelName, now)
	if !available && err == nil {
		err = ReconcileCodeProviderQuotaChannel(channel.Id, now)
	}
	return available, err
}

func CacheGetChannel(id int) (*Channel, error) {
	if !common.MemoryCacheEnabled {
		return GetChannelById(id, true)
	}
	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()

	c, ok := channelsIDM[id]
	if !ok {
		return nil, fmt.Errorf("渠道# %d，已不存在", id)
	}
	return c, nil
}

func CacheGetChannelInfo(id int) (*ChannelInfo, error) {
	if !common.MemoryCacheEnabled {
		channel, err := GetChannelById(id, true)
		if err != nil {
			return nil, err
		}
		return &channel.ChannelInfo, nil
	}
	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()

	c, ok := channelsIDM[id]
	if !ok {
		return nil, fmt.Errorf("渠道# %d，已不存在", id)
	}
	return &c.ChannelInfo, nil
}

func CacheUpdateChannelStatus(id int, status int) {
	if !common.MemoryCacheEnabled {
		return
	}
	channelSyncLock.Lock()
	defer channelSyncLock.Unlock()
	if channel, ok := channelsIDM[id]; ok {
		channel.Status = status
	}
	if status != common.ChannelStatusEnabled {
		// delete the channel from group2model2channels
		for group, model2channels := range group2model2channels {
			for model, channels := range model2channels {
				for i, channelId := range channels {
					if channelId == id {
						// remove the channel from the slice
						group2model2channels[group][model] = append(channels[:i], channels[i+1:]...)
						break
					}
				}
			}
		}
	} else if channel, ok := channelsIDM[id]; ok {
		// Re-enable the channel in the in-memory candidate index immediately.
		// Status updates remove disabled channels from this index, so only
		// changing the cached status would otherwise leave the channel absent
		// until the next full cache sync.
		if group2model2channels == nil {
			group2model2channels = make(map[string]map[string][]int)
		}
		for _, group := range channel.GetGroups() {
			if _, ok := group2model2channels[group]; !ok {
				group2model2channels[group] = make(map[string][]int)
			}
			for _, modelName := range channel.GetModels() {
				models := group2model2channels[group][modelName]
				alreadyPresent := false
				for _, channelID := range models {
					if channelID == id {
						alreadyPresent = true
						break
					}
				}
				if alreadyPresent {
					continue
				}
				models = append(models, id)
				sort.Slice(models, func(i, j int) bool {
					left := channelsIDM[models[i]]
					right := channelsIDM[models[j]]
					if left == nil || right == nil {
						return models[i] < models[j]
					}
					return left.GetPriority() > right.GetPriority()
				})
				group2model2channels[group][modelName] = models
			}
		}
	}
}

func CacheUpdateChannel(channel *Channel) {
	if !common.MemoryCacheEnabled {
		return
	}
	channelSyncLock.Lock()
	if channel == nil {
		channelSyncLock.Unlock()
		return
	}

	if channelsIDM == nil {
		channelsIDM = make(map[int]*Channel)
	}
	if oldChannel, ok := channelsIDM[channel.Id]; ok {
		logger.LogDebug(nil, "CacheUpdateChannel before: id=%d, name=%s, status=%d, polling_index=%d", channel.Id, channel.Name, channel.Status, oldChannel.ChannelInfo.MultiKeyPollingIndex)
	}
	channelsIDM[channel.Id] = channel
	if channel2advancedCustomConfig == nil {
		channel2advancedCustomConfig = make(map[int]*dto.AdvancedCustomConfig)
	}
	delete(channel2advancedCustomConfig, channel.Id)
	if channel.Type == constant.ChannelTypeAdvancedCustom {
		if config := readAdvancedCustomConfig(channel.OtherSettings); config != nil {
			channel2advancedCustomConfig[channel.Id] = config
		}
	}
	logger.LogDebug(nil, "CacheUpdateChannel after: id=%d, name=%s, status=%d, polling_index=%d", channel.Id, channel.Name, channel.Status, channel.ChannelInfo.MultiKeyPollingIndex)
	// Lock ordering: do NOT hold channelSyncLock while calling
	// InvalidatePricingCache. GetPricing acquires updatePricingLock first and then
	// channelSyncLock.RLock (via loadPricingAdvancedCustomConfigs); acquiring
	// updatePricingLock while holding channelSyncLock would be an AB-BA deadlock.
	channelSyncLock.Unlock()
	InvalidatePricingCache()
}
