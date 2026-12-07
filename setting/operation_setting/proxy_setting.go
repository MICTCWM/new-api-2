// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package operation_setting

import "github.com/QuantumNous/new-api/setting/proxy"

// 代理订阅与规则管理功能的 option key 与持久化数据模型。
// 存储模式与项目其它 operation_setting 一致：key-value 存于 options 表，运行时读写 common.OptionMap。
const (
	// ProxySubscriptionURLOptionKey 保存订阅地址。
	ProxySubscriptionURLOptionKey = "ProxySubscriptionURL"
	// ProxySubscriptionDataOptionKey 保存订阅解析后的节点缓存（JSON 形态 SubscriptionData）。
	ProxySubscriptionDataOptionKey = "ProxySubscriptionData"
	// ProxyRulesOptionKey 保存规则列表（JSON 形态 []Rule）。
	ProxyRulesOptionKey = "ProxyRules"
)

// SubscriptionData 是订阅缓存（节点列表+抓取时间），以 JSON 字符串存入 option。
type SubscriptionData struct {
	FetchedAt int64        `json:"fetched_at"`
	Nodes     []proxy.Node `json:"nodes"`
}

// Rule 是一条代理规则：把选定渠道的 ChannelSettings.Proxy 统一写入一个节点的 ProxyURL。
// Command/Command Go 聚合渠道可以进一步只代理所选号池账号（AccountIDs），
// 此时该渠道不写渠道级代理，仅给这些账号写入专属代理。
// 以 JSON 字符串存入 option（[]Rule）。
type Rule struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ChannelIDs []int  `json:"channel_ids"`
	// AccountIDs 是号池账号 ID 白名单；为空表示按渠道整体代理（历史行为）。
	AccountIDs []uint     `json:"account_ids,omitempty"`
	Node       proxy.Node `json:"node"`
	ProxyURL   string     `json:"proxy_url"`
	// RelayPort 是 Xray 中继本地 socks 监听端口。持久化后重启按固定端口恢复，
	// 避免运行时端口计数器重置导致渠道里保存的 ProxyURL 与实际监听端口错位。
	// 历史数据可为 0，此时从 ProxyURL 解析。
	RelayPort int   `json:"relay_port,omitempty"`
	CreatedAt int64 `json:"created_at"`
}
