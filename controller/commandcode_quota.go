// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package controller

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
)

// commandPoolQuotaEmptyMessage 是池化 Command (62) 在池内没有可用账号时的查询
// 失败文案；渠道 Key 为空但池可用是合法配置，不能报成"缺少 api key"。
const commandPoolQuotaEmptyMessage = "command channel: 账号池内无可用账号，请先导入 Command Code 账号"

// 额度查询的上游与校准入口，抽成变量便于测试替换，避免测试真的打上游。
var (
	commandcodeQuotaFetcher = func(ctx context.Context, client *http.Client, origin, apiKey string) (*service.CommandcodeQuotaReport, error) {
		return service.FetchCommandcodeQuotaReport(ctx, client, origin, apiKey)
	}
	commandChannelCalibrator = service.CalibrateCommandChannelWithClient
)

// GetCommandcodeChannelQuota 查询 Command 渠道对应 commandcode.ai 账号的额度。
// 数据来自上游 /alpha/* 端点（whoami / billing/credits / billing/subscriptions
// / usage/summary），归一化后返回，供管理面板展示三条额度进度条、信用余额、
// 套餐与账期累计。
func GetCommandcodeChannelQuota(c *gin.Context) {
	channelId, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, fmt.Errorf("invalid channel id: %w", err))
		return
	}

	ch, err := model.GetChannelById(channelId, true)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if ch == nil {
		c.JSON(http.StatusOK, gin.H{"success": false, "message": "channel not found"})
		return
	}
	if ch.Type != constant.ChannelTypeCommand {
		c.JSON(http.StatusOK, gin.H{"success": false, "message": "channel type is not Command"})
		return
	}
	if ch.ChannelInfo.IsMultiKey {
		c.JSON(http.StatusOK, gin.H{"success": false, "message": "multi-key channel is not supported"})
		return
	}

	// Pool-served channels have no channel-level key requirement: Command (62)
	// joins pool mode once accounts are imported, and a pooled channel may leave
	// its key empty exactly like Command Go (63). Fall back to a pool account key
	// for the quota lookup; selection is read-only, so it neither advances the
	// round-robin cursor nor changes account health counters.
	poolServed := model.ChannelUsesCommandAccountPool(ch)
	apiKey := strings.TrimSpace(ch.Key)
	if apiKey == "" {
		if !poolServed {
			c.JSON(http.StatusOK, gin.H{"success": false, "message": "command channel: api key is required"})
			return
		}
		account, accountErr := service.FirstUsableCommandGoAccount(ch.Id)
		if accountErr != nil {
			common.ApiError(c, accountErr)
			return
		}
		if account == nil || strings.TrimSpace(account.ApiKey) == "" {
			c.JSON(http.StatusOK, gin.H{"success": false, "message": commandPoolQuotaEmptyMessage})
			return
		}
		apiKey = strings.TrimSpace(account.ApiKey)
	}

	client, err := service.GetHttpClientWithProxy(ch.GetSetting().Proxy)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	origin := service.CommandcodeOriginFromBaseURL(ch.GetBaseURL())
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()

	report, err := commandcodeQuotaFetcher(ctx, client, origin, apiKey)
	if err != nil {
		common.SysError("failed to fetch commandcode quota: " + err.Error())
		c.JSON(http.StatusOK, gin.H{"success": false, "message": err.Error()})
		return
	}
	// credit → USD 换算按渠道当前模型列表与映射目标进行（仅 GOAT 且模型命中
	// 额度表时生效），让对话框三条窗口能统一按美元展示。
	service.AttachCommandcodeUSDConversion(report, service.CommandChannelUSDModelCandidates(ch))
	// 每次额度查询即一次校准：小时/周/月窗口以上游为准（尽力而为，
	// 校准失败不影响本次查询结果）。池化渠道的用量记在池账号上，渠道级窗口
	// 对它没有意义，因此只对非池化渠道做渠道级校准。
	if !poolServed {
		if _, calibErr := commandChannelCalibrator(c.Request.Context(), ch, client, time.Now().UTC(), true); calibErr != nil {
			common.SysError("command usage calibration failed: " + calibErr.Error())
		}
	}
	common.ApiSuccess(c, report)
}
