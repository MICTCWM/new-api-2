// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package model

import (
	"fmt"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"gorm.io/gorm"
)

// Command 渠道账号池：一个使用账号池的渠道（Command 62 / Command Go 63）
// 下挂多个 commandcode.ai 账号，每个账号持有一把 user_* 上游密钥。
// "是否使用账号池"统一由 constant.UsesCommandAccountPool 判定，本文件不
// 重复判断渠道类型。
//
// ApiKey 沿用项目对渠道密钥的存储惯例：明文存储（Channel.Key 同样明文），
// 不做额外加密。若后续引入密钥加密，需在此统一处理读写。
const (
	CommandGoAccountStatusActive  = "active"
	CommandGoAccountStatusError   = "error"
	CommandGoAccountStatusNoQuota = "no_quota"

	// CommandGoAccountDefaultName 是导入后尚未拿到 whoami 账户名时的占位名。
	CommandGoAccountDefaultName = "Command Code 账户"

	// CommandGoAccountFailureThreshold 是自动标记 error（红标）的连续失败阈值。
	CommandGoAccountFailureThreshold = 20
)

// CommandGoAccount 是渠道账号池中的单个上游账号。表名与结构保持不变：
// Command (62) 与 Command Go (63) 共用同一张池表。
type CommandGoAccount struct {
	Id                  uint   `json:"id" gorm:"primaryKey"`
	ChannelId           int    `json:"channel_id" gorm:"not null;index;uniqueIndex:idx_command_go_channel_api_key,priority:1"`
	Name                string `json:"name" gorm:"type:varchar(255);not null;default:''"`
	ApiKey              string `json:"-" gorm:"type:varchar(255);not null;uniqueIndex:idx_command_go_channel_api_key,priority:2"`
	Status              string `json:"status" gorm:"type:varchar(16);not null;default:'active';index"`
	ConsecutiveFailures int    `json:"consecutive_failures" gorm:"not null;default:0"`
	LastError           string `json:"last_error" gorm:"type:text"`
	LastUsedAt          int64  `json:"last_used_at" gorm:"bigint;not null;default:0;index"`
	LastRefreshedAt     int64  `json:"last_refreshed_at" gorm:"bigint;not null;default:0"`
	LastRefreshError    string `json:"last_refresh_error" gorm:"type:text"`
	PlanId              string `json:"plan_id" gorm:"type:varchar(128);not null;default:''"`
	// Credits 是信用余额 JSON 快照：{monthly,purchased,free,total_remaining}
	Credits string `json:"credits" gorm:"type:text"`
	// WindowUsage 是 5 小时/周/月窗口 JSON 快照。
	WindowUsage    string `json:"window_usage" gorm:"type:text"`
	QuotaAvailable bool   `json:"quota_available" gorm:"not null;default:false"`
	// Proxy 是该账号专属的出口代理（由代理规则按账号选择写入）。非空时覆盖
	// 渠道级 Proxy，只影响本账号的上游请求；为空时沿用渠道代理（兼容旧行为）。
	Proxy     string `json:"proxy" gorm:"type:varchar(512);not null;default:''"`
	CreatedAt int64  `json:"created_at" gorm:"bigint"`
	UpdatedAt int64  `json:"updated_at" gorm:"bigint"`
}

// CommandGoCreditsSnapshot 对应 Credits 字段的 JSON 结构。
type CommandGoCreditsSnapshot struct {
	Monthly        float64 `json:"monthly"`
	Purchased      float64 `json:"purchased"`
	Free           float64 `json:"free"`
	TotalRemaining float64 `json:"total_remaining"`
}

// CommandGoWindowSnapshot 对应 5 小时/周窗口的 JSON 结构。
// Used/Cap 是上游 credit 原值；UsedUSD/CapUSD 是按渠道模型换算的美元等值
// （展示用，无法换算时为 0）。
type CommandGoWindowSnapshot struct {
	Used    float64 `json:"used"`
	Cap     float64 `json:"cap"`
	Percent float64 `json:"percent"`
	ResetAt int64   `json:"reset_at"`
	UsedUSD float64 `json:"used_usd"`
	CapUSD  float64 `json:"cap_usd"`
}

// CommandGoMonthlyWindowSnapshot 对应月度窗口的 JSON 结构。
// 能换算美元时（GOAT + 模型命中额度表）整条窗口（Used/Cap/Remaining）都是
// 美元；否则（非 GOAT 套餐、或 GOAT 但模型未收录）是 credit 口径，此时
// CapUSD/UsedUSD/RemainingUSD 全为 0，前端据此降级：账号卡额度环只留标签、
// 数值位显示 `-`（不渲染 0 / 0 与 0%），额度对话框隐藏月度卡片。
// Total 为历史字段，当前未使用。
type CommandGoMonthlyWindowSnapshot struct {
	Used         float64 `json:"used"`
	Cap          float64 `json:"cap"`
	Percent      float64 `json:"percent"`
	Remaining    float64 `json:"remaining"`
	Total        float64 `json:"total"`
	ResetAt      int64   `json:"reset_at"`
	UsedUSD      float64 `json:"used_usd"`
	CapUSD       float64 `json:"cap_usd"`
	RemainingUSD float64 `json:"remaining_usd"`
}

// CommandGoWindowUsageSnapshot 对应 WindowUsage 字段的 JSON 结构。
type CommandGoWindowUsageSnapshot struct {
	FiveHour CommandGoWindowSnapshot        `json:"five_hour"`
	Weekly   CommandGoWindowSnapshot        `json:"weekly"`
	Monthly  CommandGoMonthlyWindowSnapshot `json:"monthly"`
}

// CommandGoAccountSummary 是渠道账号池的状态汇总。
type CommandGoAccountSummary struct {
	Total   int `json:"total"`
	Active  int `json:"active"`
	Error   int `json:"error"`
	NoQuota int `json:"no_quota"`
}

func (account *CommandGoAccount) BeforeCreate(tx *gorm.DB) error {
	if account.Status == "" {
		account.Status = CommandGoAccountStatusActive
	}
	if account.Name == "" {
		account.Name = CommandGoAccountDefaultName
	}
	return nil
}

func GetCommandGoAccount(channelID int, accountID uint) (*CommandGoAccount, error) {
	account := &CommandGoAccount{}
	if err := DB.Where("channel_id = ? AND id = ?", channelID, accountID).First(account).Error; err != nil {
		return nil, err
	}
	return account, nil
}

func ListCommandGoAccountsByChannel(channelID int) ([]CommandGoAccount, error) {
	var accounts []CommandGoAccount
	if err := DB.Where("channel_id = ?", channelID).Order("id ASC").Find(&accounts).Error; err != nil {
		return nil, err
	}
	return accounts, nil
}

// ListCommandGoAccountsByIDs 按账号 ID 批量读取，供代理规则校验账号归属与回填。
func ListCommandGoAccountsByIDs(ids []uint) ([]CommandGoAccount, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var accounts []CommandGoAccount
	if err := DB.Where("id IN ?", ids).Order("id ASC").Find(&accounts).Error; err != nil {
		return nil, err
	}
	return accounts, nil
}

// SetCommandGoAccountProxy 为一批账号写入专属代理；proxy 为空即清除。
func SetCommandGoAccountProxy(ids []uint, proxy string) error {
	if len(ids) == 0 {
		return nil
	}
	return DB.Model(&CommandGoAccount{}).Where("id IN ?", ids).Update("proxy", proxy).Error
}

// ClearCommandGoAccountProxyIfMatches 只清除代理恰好等于 proxy 的账号，
// 避免规则删除/编辑时误清管理员后来手动设置的账号代理。返回清除数量。
func ClearCommandGoAccountProxyIfMatches(ids []uint, proxy string) (int64, error) {
	if len(ids) == 0 || proxy == "" {
		return 0, nil
	}
	res := DB.Model(&CommandGoAccount{}).
		Where("id IN ? AND proxy = ?", ids, proxy).
		Update("proxy", "")
	return res.RowsAffected, res.Error
}

func CountCommandGoAccountsByChannel(channelID int) (int64, error) {
	var count int64
	if err := DB.Model(&CommandGoAccount{}).Where("channel_id = ?", channelID).Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

// ChannelUsesCommandAccountPool reports whether requests to this channel are
// currently served by the shared account pool instead of the channel key.
//
// Command Go (63) is always pool-served: its key field is only a placeholder.
// Command (62) keeps working as a single-key channel and joins pool mode as
// soon as at least one account has been imported, so historical 62 channels
// need no migration. Any lookup failure falls back to single-key mode instead
// of failing the request.
func ChannelUsesCommandAccountPool(channel *Channel) bool {
	return channelUsesCommandAccountPool(DB, channel)
}

// channelUsesCommandAccountPool is the transaction-aware form of
// ChannelUsesCommandAccountPool. Callers already inside a transaction must pass
// that transaction so the account lookup reuses the same connection instead of
// opening a second one.
func channelUsesCommandAccountPool(db *gorm.DB, channel *Channel) bool {
	if channel == nil || !constant.UsesCommandAccountPool(channel.Type) {
		return false
	}
	if channel.Type == constant.ChannelTypeCommandGo {
		return true
	}
	if db == nil || !db.Migrator().HasTable(&CommandGoAccount{}) {
		return false
	}
	// Existence is enough and cheaper than counting: routing only needs to know
	// whether the channel has joined pool mode at all. Unusable accounts are
	// filtered out later by SelectCommandGoAccount.
	var account CommandGoAccount
	err := db.Select("id").Where("channel_id = ?", channel.Id).Limit(1).Find(&account).Error
	if err != nil {
		common.SysError(fmt.Sprintf("failed to look up command pool accounts for channel #%d: %v", channel.Id, err))
		return false
	}
	return account.Id > 0
}

func FindCommandGoAccountsByApiKeys(channelID int, apiKeys []string) ([]CommandGoAccount, error) {
	if len(apiKeys) == 0 {
		return nil, nil
	}
	var accounts []CommandGoAccount
	if err := DB.Where("channel_id = ? AND api_key IN ?", channelID, apiKeys).Find(&accounts).Error; err != nil {
		return nil, err
	}
	return accounts, nil
}

func CreateCommandGoAccount(account *CommandGoAccount) error {
	return DB.Create(account).Error
}

// UpdateCommandGoAccountSnapshot 原子地写回一次刷新结果。
func UpdateCommandGoAccountSnapshot(channelID int, accountID uint, updates map[string]interface{}) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		return tx.Model(&CommandGoAccount{}).
			Where("channel_id = ? AND id = ?", channelID, accountID).
			Updates(updates).Error
	})
}

// commandGoNow is overridable in tests so the round-robin cursor can be
// driven deterministically.
var commandGoNow = time.Now

// SelectCommandGoAccount 选取最久未用的可用账号并占用之（更新 last_used_at）。
// 可用账号：status=active 且（quota_available=true 或尚未刷新过的新账号）。
// 无可用账号时返回 (nil, nil)。
func SelectCommandGoAccount(channelID int) (*CommandGoAccount, error) {
	return selectCommandGoAccount(channelID, 0)
}

// SelectCommandGoAccountPreferred 优先选择会话已绑定的账号，使同一对话尽量落在
// 同一个上游账号；该账号不可用（禁用/无额度/已删除）时回退到最久未用轮换。
func SelectCommandGoAccountPreferred(channelID int, preferredAccountID uint) (*CommandGoAccount, error) {
	return selectCommandGoAccount(channelID, preferredAccountID)
}

func selectCommandGoAccount(channelID int, preferredAccountID uint) (*CommandGoAccount, error) {
	var selected *CommandGoAccount
	err := DB.Transaction(func(tx *gorm.DB) error {
		var account CommandGoAccount
		query := func() *gorm.DB {
			return lockForUpdate(tx).
				Where("channel_id = ? AND status = ? AND (quota_available = ? OR last_refreshed_at = 0)",
					channelID, CommandGoAccountStatusActive, true)
		}
		if preferredAccountID > 0 {
			err := query().Where("id = ?", preferredAccountID).First(&account).Error
			if err != nil && err != gorm.ErrRecordNotFound {
				return err
			}
			if err == nil {
				return touchCommandGoAccount(tx, &account, &selected)
			}
		}
		err := query().
			Order("last_used_at ASC").Order("id ASC").First(&account).Error
		if err == gorm.ErrRecordNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		return touchCommandGoAccount(tx, &account, &selected)
	})
	if err != nil {
		return nil, err
	}
	return selected, nil
}

// touchCommandGoAccount 推进轮换游标并占用选中的账号。
func touchCommandGoAccount(tx *gorm.DB, account *CommandGoAccount, selected **CommandGoAccount) error {
	// Make the cursor strictly increasing even under same-second concurrency,
	// so N selections rotate evenly instead of always picking the smallest id.
	next := commandGoNow().Unix()
	if account.LastUsedAt >= next {
		next = account.LastUsedAt + 1
	}
	if err := tx.Model(&CommandGoAccount{}).
		Where("id = ?", account.Id).
		Update("last_used_at", next).Error; err != nil {
		return err
	}
	account.LastUsedAt = next
	*selected = account
	return nil
}

// FirstUsableCommandGoAccount selects the first usable account for a channel
// (status=active and either quota_available or never refreshed) without touching
// the round-robin cursor or any account health counter. Read-only callers —
// quota display, channel tests — need an account to look at, not to consume;
// only SelectCommandGoAccount advances the cursor for real relay traffic.
// Returns (nil, nil) when the pool holds no usable account.
func FirstUsableCommandGoAccount(channelID int) (*CommandGoAccount, error) {
	var account CommandGoAccount
	err := DB.Where("channel_id = ? AND status = ? AND (quota_available = ? OR last_refreshed_at = 0)",
		channelID, CommandGoAccountStatusActive, true).
		Order("id ASC").First(&account).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &account, nil
}

func RecordCommandGoAccountSuccess(accountID uint) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		return tx.Model(&CommandGoAccount{}).
			Where("id = ?", accountID).
			Updates(map[string]interface{}{
				"consecutive_failures": 0,
				"last_error":           "",
			}).Error
	})
}

// RecordCommandGoAccountFailure 累加连续失败次数；达到阈值后置 error（红标）。
// 该状态只能通过 RecoverCommandGoAccounts 手动恢复。
func RecordCommandGoAccountFailure(accountID uint, errMsg string) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var account CommandGoAccount
		if err := lockForUpdate(tx).Where("id = ?", accountID).First(&account).Error; err != nil {
			return err
		}
		account.ConsecutiveFailures++
		account.LastError = errMsg
		if account.ConsecutiveFailures >= CommandGoAccountFailureThreshold {
			account.Status = CommandGoAccountStatusError
		}
		return tx.Model(&CommandGoAccount{}).
			Where("id = ?", accountID).
			Updates(map[string]interface{}{
				"consecutive_failures": account.ConsecutiveFailures,
				"last_error":           account.LastError,
				"status":               account.Status,
			}).Error
	})
}

func MarkCommandGoAccountNoQuota(accountID uint, reason string) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		updates := map[string]interface{}{"status": CommandGoAccountStatusNoQuota}
		if reason != "" {
			updates["last_error"] = reason
		}
		return tx.Model(&CommandGoAccount{}).
			Where("id = ?", accountID).
			Updates(updates).Error
	})
}

// RecoverCommandGoAccounts 手动恢复账号：status→active、连续失败清零，并清除
// quota_available 的旧判定（管理员覆盖）。后续刷新会重新判定额度可用性。
func RecoverCommandGoAccounts(channelID int, ids []uint) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	var affected int64
	err := DB.Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&CommandGoAccount{}).
			Where("channel_id = ? AND id IN ?", channelID, ids).
			Updates(map[string]interface{}{
				"status":               CommandGoAccountStatusActive,
				"consecutive_failures": 0,
				"quota_available":      true,
			})
		affected = result.RowsAffected
		return result.Error
	})
	return affected, err
}

// DeleteCommandGoAccounts 按 id 删除；ids 为空时按 status 批量删除（仅 error/no_quota）。
func DeleteCommandGoAccounts(channelID int, ids []uint, status string) (int64, error) {
	if len(ids) == 0 {
		if status != CommandGoAccountStatusError && status != CommandGoAccountStatusNoQuota {
			return 0, fmt.Errorf("必须提供账号 id，或指定 error/no_quota 状态进行批量删除")
		}
	}
	var affected int64
	err := DB.Transaction(func(tx *gorm.DB) error {
		query := tx.Where("channel_id = ?", channelID)
		if len(ids) > 0 {
			query = query.Where("id IN ?", ids)
		} else {
			query = query.Where("status = ?", status)
		}
		result := query.Delete(&CommandGoAccount{})
		affected = result.RowsAffected
		return result.Error
	})
	return affected, err
}

// deleteCommandGoAccountsForChannels 删除渠道下的全部池账号（渠道删除时级联）。
// 表尚未迁移时跳过，兼容旧库与测试夹具。
func deleteCommandGoAccountsForChannels(tx *gorm.DB, channelIDs []int) error {
	if len(channelIDs) == 0 || !tx.Migrator().HasTable(&CommandGoAccount{}) {
		return nil
	}
	return tx.Where("channel_id IN ?", channelIDs).Delete(&CommandGoAccount{}).Error
}

// CopyCommandGoAccounts 复制源渠道的池账号到目标渠道。
func CopyCommandGoAccounts(srcChannelID, dstChannelID int) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		return copyCommandGoAccountsTx(tx, srcChannelID, dstChannelID)
	})
}

// copyCommandGoAccountsTx copies pool accounts inside an existing transaction.
func copyCommandGoAccountsTx(tx *gorm.DB, srcChannelID, dstChannelID int) error {
	if !tx.Migrator().HasTable(&CommandGoAccount{}) {
		return nil
	}
	var accounts []CommandGoAccount
	if err := tx.Where("channel_id = ?", srcChannelID).Find(&accounts).Error; err != nil {
		return err
	}
	for i := range accounts {
		clone := accounts[i]
		clone.Id = 0
		clone.ChannelId = dstChannelID
		clone.LastUsedAt = 0
		clone.CreatedAt = 0
		clone.UpdatedAt = 0
		if err := tx.Create(&clone).Error; err != nil {
			return err
		}
	}
	return nil
}
