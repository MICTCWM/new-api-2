// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mustCreateCommandPoolChannel(t *testing.T, name string, keys ...string) (*model.Channel, []uint) {
	t.Helper()
	channel := &model.Channel{
		Name:   name,
		Type:   constant.ChannelTypeCommand,
		Status: common.ChannelStatusEnabled,
		Key:    "placeholder-" + name,
	}
	require.NoError(t, model.DB.Create(channel).Error)
	ids := make([]uint, 0, len(keys))
	for _, key := range keys {
		account := &model.CommandGoAccount{
			ChannelId: channel.Id,
			Name:      key,
			ApiKey:    "sk-" + key,
			Status:    model.CommandGoAccountStatusActive,
		}
		require.NoError(t, model.DB.Create(account).Error)
		ids = append(ids, account.Id)
	}
	return channel, ids
}

func accountProxyAt(t *testing.T, id uint) string {
	t.Helper()
	var account model.CommandGoAccount
	require.NoError(t, model.DB.Where("id = ?", id).First(&account).Error)
	return account.Proxy
}

func channelProxyAt(t *testing.T, channel *model.Channel) string {
	t.Helper()
	ch, err := model.GetChannelById(channel.Id, true)
	require.NoError(t, err)
	return ch.GetSetting().Proxy
}

// 账号级规则：只给选中的号池账号写入代理，不写渠道级代理，未选账号不受影响。
func TestCreateProxyRule_AccountModeOnlyProxiesSelectedAccounts(t *testing.T) {
	db := newProxyManageTestDB(t)
	_ = db
	channel, ids := mustCreateCommandPoolChannel(t, "cmd-pool", "a1", "a2", "a3")

	rule, err := CreateProxyRule(context.Background(), "acc-rule", []int{channel.Id}, []uint{ids[0]}, mkDirectNode("n", "10.0.0.8", 1080))
	require.NoError(t, err)

	assert.Empty(t, channelProxyAt(t, channel), "账号级规则不应写渠道级代理")
	assert.Equal(t, rule.ProxyURL, accountProxyAt(t, ids[0]))
	assert.Empty(t, accountProxyAt(t, ids[1]))
	assert.Empty(t, accountProxyAt(t, ids[2]))
	assert.Equal(t, []uint{ids[0]}, rule.AccountIDs)
}

// 账号必须属于所选渠道；跨渠道选择直接拒绝且不落规则。
func TestCreateProxyRule_RejectsForeignAccount(t *testing.T) {
	db := newProxyManageTestDB(t)
	_ = db
	selected, _ := mustCreateCommandPoolChannel(t, "cmd-a", "a1")
	_, otherIDs := mustCreateCommandPoolChannel(t, "cmd-b", "b1")

	_, err := CreateProxyRule(context.Background(), "bad", []int{selected.Id}, []uint{otherIDs[0]}, mkDirectNode("n", "10.0.0.8", 1080))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "不属于所选渠道")
	assert.Empty(t, LoadProxyRules())
}

// 同一账号不能同时绑定两条规则，避免后写覆盖导致前一条静默失效。
func TestCreateProxyRule_RejectsDuplicateAccountBinding(t *testing.T) {
	db := newProxyManageTestDB(t)
	_ = db
	channel, ids := mustCreateCommandPoolChannel(t, "cmd-dup", "a1")

	_, err := CreateProxyRule(context.Background(), "first", []int{channel.Id}, []uint{ids[0]}, mkDirectNode("n", "10.0.0.8", 1080))
	require.NoError(t, err)

	_, err = CreateProxyRule(context.Background(), "second", []int{channel.Id}, []uint{ids[0]}, mkDirectNode("m", "10.0.0.9", 1080))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "已被代理规则「first」使用")
}

// 编辑：整渠道规则改为账号级时清空渠道级代理，避免未选账号继续走该出口。
func TestUpdateProxyRule_SwitchToAccountModeClearsChannelProxy(t *testing.T) {
	db := newProxyManageTestDB(t)
	_ = db
	channel, ids := mustCreateCommandPoolChannel(t, "cmd-switch", "a1", "a2")

	created, err := CreateProxyRule(context.Background(), "whole", []int{channel.Id}, nil, mkDirectNode("n", "10.0.0.8", 1080))
	require.NoError(t, err)
	require.Equal(t, created.ProxyURL, channelProxyAt(t, channel))

	updated, err := UpdateProxyRule(context.Background(), created.ID, "scoped", []int{channel.Id}, []uint{ids[1]}, created.Node)
	require.NoError(t, err)
	assert.Empty(t, channelProxyAt(t, channel))
	assert.Equal(t, updated.ProxyURL, accountProxyAt(t, ids[1]))
	assert.Empty(t, accountProxyAt(t, ids[0]))
}

// 删除规则：只清除恰好等于本规则代理的账号，手工配置保留。
func TestDeleteProxyRule_ClearsOnlyMatchingAccountProxy(t *testing.T) {
	db := newProxyManageTestDB(t)
	_ = db
	channel, ids := mustCreateCommandPoolChannel(t, "cmd-del", "a1", "a2")

	rule, err := CreateProxyRule(context.Background(), "acc", []int{channel.Id}, ids, mkDirectNode("n", "10.0.0.8", 1080))
	require.NoError(t, err)
	require.Equal(t, rule.ProxyURL, accountProxyAt(t, ids[0]))

	require.NoError(t, model.SetCommandGoAccountProxy([]uint{ids[1]}, "socks5://127.0.0.1:7890"))
	require.NoError(t, DeleteProxyRule(context.Background(), rule.ID))

	assert.Empty(t, accountProxyAt(t, ids[0]))
	assert.Equal(t, "socks5://127.0.0.1:7890", accountProxyAt(t, ids[1]))
	assert.Empty(t, LoadProxyRules())
}
