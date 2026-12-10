// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/require"

	"github.com/gin-gonic/gin"
)

func newRetryTestContext(t *testing.T) (*gin.Context, *relaycommon.RelayInfo) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	return c, &relaycommon.RelayInfo{}
}

// markFastFirstTokenEmitted 让状态进入「占位词已写出」。
func markFastFirstTokenEmitted(t *testing.T, c *gin.Context, info *relaycommon.RelayInfo) {
	t.Helper()
	state := relaycommon.NewFastFirstTokenState("The", time.Now().Add(time.Hour))
	state.SetWriter(func(ctx *gin.Context) error {
		ctx.Render(-1, common.CustomEvent{Data: `data: {"placeholder":true}`})
		return nil
	})
	state.SetWriteGuard(func(fn func() error) error { return fn() })
	require.NoError(t, state.TryEmit(c))
	require.True(t, state.Emitted())
	info.FastFirstToken = state
}

func apiErrorWithStatus(code int) *types.NewAPIError {
	return types.NewErrorWithStatusCode(fmt.Errorf("upstream failed"), types.ErrorCodeEmptyResponse, code)
}

// TestShouldRetryAfterFastFirstToken：占位词已发出后，「流已提交」不再是停止兜底的
// 理由；只有换渠道也修不好的客户端错误、没有重试预算、客户端已断开才不重试。
func TestShouldRetryAfterFastFirstToken(t *testing.T) {
	// 没启用 / 没注入过：这条旁路不生效，完全交给 shouldRetry。
	{
		c, info := newRetryTestContext(t)
		require.False(t, shouldRetryAfterFastFirstToken(c, info, apiErrorWithStatus(502), 3))
	}
	{
		c, info := newRetryTestContext(t)
		info.FastFirstToken = relaycommon.NewFastFirstTokenState("The", time.Now())
		require.False(t, shouldRetryAfterFastFirstToken(c, info, apiErrorWithStatus(502), 3),
			"占位词没写出去时不能走这条旁路")
	}

	cases := []struct {
		name       string
		statusCode int
		retryTimes int
		want       bool
	}{
		{"上游 500", 500, 3, true},
		{"空响应 502", 502, 3, true},
		{"空闲超时 504（always-skip 但占位词已发出仍换渠道）", 504, 3, true},
		{"上游限流 429", 429, 3, true},
		{"密钥失效 401（默认换渠道）", 401, 3, true},
		{"客户端错误 400 不换渠道", 400, 3, false},
		{"408 沿用既有默认：不换渠道", 408, 3, false},
		{"成功码不重试", 200, 3, false},
		{"没有重试预算", 502, 0, false},
	}
	for _, tc := range cases {
		c, info := newRetryTestContext(t)
		markFastFirstTokenEmitted(t, c, info)
		require.Equalf(t, tc.want, shouldRetryAfterFastFirstToken(c, info, apiErrorWithStatus(tc.statusCode), tc.retryTimes), tc.name)
	}

	// 客户端已断开：不再重试。
	{
		c, info := newRetryTestContext(t)
		markFastFirstTokenEmitted(t, c, info)
		ctx, cancel := context.WithCancel(context.Background())
		c.Request = c.Request.WithContext(ctx)
		cancel()
		require.False(t, shouldRetryAfterFastFirstToken(c, info, apiErrorWithStatus(502), 3))
	}

	// 指定了具体渠道：不换渠道（与 shouldRetry 一致）。
	{
		c, info := newRetryTestContext(t)
		markFastFirstTokenEmitted(t, c, info)
		c.Set("specific_channel_id", 1)
		require.False(t, shouldRetryAfterFastFirstToken(c, info, apiErrorWithStatus(502), 3))
	}

	// nil 安全。
	require.False(t, shouldRetryAfterFastFirstToken(nil, nil, nil, 3))
	_ = http.StatusOK
}
