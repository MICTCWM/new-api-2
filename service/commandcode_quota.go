// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// Command Code（commandcode.ai）账号额度查询。
// 上游为未公开文档的 /alpha/* 端点，解析层做了防御性兼容（字段命名
// camelCase/snake_case、时间戳 epoch 毫秒/秒/ISO、信封包裹 data 等），
// 归一化逻辑对齐社区项目 MAXeaglet/commandcode-usage（MIT）。
// 端点（均为 GET + Authorization: Bearer <渠道密钥>）：
//
//	/alpha/whoami                 → 账户身份、orgId
//	/alpha/billing/credits        → 信用余额 + 5h/周滚动窗口 + 限流状态
//	/alpha/billing/subscriptions  → 套餐与账期（?orgId= 取自 whoami）
//	/alpha/usage/summary          → 账期累计聚合

const (
	CommandcodeDefaultOrigin = "https://api.commandcode.ai"
	commandcodeFetchTimeout  = 15 * time.Second
	commandcodeUserAgent     = "new-api-commandcode-quota/1.0"
)

// commandcodePlan 描述一个已知套餐的月度信用额（来自社区对官方 CLI 的逆向，
// 官方未文档化；未知套餐月度额度按 null 处理，界面自动降级为只显示余额）。
//
// 注意 MonthlyCredits 的语义与单位随套餐不同：
//   - GOAT 的真实月度额度按模型美元额度给出（见 commandGoatModelAllowanceUSD），
//     这里的 100 只是"典型美元额度"展示值，绝不能与上游 credits.monthlyCredits
//     （单位是 credit）相减；GOAT 的 credit → 美元换算必须走
//     commandGoCreditUSDValue。
//   - 其它套餐的数值是 credit 口径的典型月度额度，与上游 monthlyCredits 同单位，
//     仅用于非 GOAT 账号的月度窗口展示（原有行为，不做美元换算）。
type commandcodePlan struct {
	Name           string
	MonthlyCredits float64
}

var commandcodeKnownPlans = map[string]commandcodePlan{
	"individual-go":       {Name: "Go", MonthlyCredits: 10},
	"individual-goat":     {Name: "GOAT", MonthlyCredits: 100},
	"individual-pro":      {Name: "Pro", MonthlyCredits: 30},
	"individual-pro-v1":   {Name: "Pro", MonthlyCredits: 80},
	"individual-provider": {Name: "Provider", MonthlyCredits: 15},
	"individual-max":      {Name: "Max", MonthlyCredits: 150},
	"individual-ultra":    {Name: "Ultra", MonthlyCredits: 300},
	"teams-pro":           {Name: "Teams Pro", MonthlyCredits: 40},
}

// commandcodePlanPrefixes 最长前缀优先：individual-pro-v1 应胜过 individual-pro。
var commandcodePlanPrefixes = func() []string {
	prefixes := make([]string, 0, len(commandcodeKnownPlans))
	for p := range commandcodeKnownPlans {
		prefixes = append(prefixes, p)
	}
	sort.Slice(prefixes, func(i, j int) bool {
		if len(prefixes[i]) != len(prefixes[j]) {
			return len(prefixes[i]) > len(prefixes[j])
		}
		return prefixes[i] < prefixes[j]
	})
	return prefixes
}()

func commandcodePlanInfo(planID string) (commandcodePlan, bool) {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(planID), "_", "-"))
	for _, prefix := range commandcodePlanPrefixes {
		if strings.HasPrefix(norm, prefix) {
			return commandcodeKnownPlans[prefix], true
		}
	}
	return commandcodePlan{}, false
}

// commandGoatMonthlyCredits 是 GOAT 每月的固定 credit 面额。主要依据是上游
// windowLimits 的 5 小时/周上限恰好是它的 20%/50%（14 = 70×20%、
// 35 = 70×50%）；同时 monthlyCredits + fiveHour.used == 70，而 usage/summary
// 的 totalCredits 是账期累计值（样例 0.6259，与 69.4346 相加为 70.06），不能
// 用来反推 70。因此月度 credit 额度按 70 计。
const commandGoatMonthlyCredits = 70.0

// commandGoatModelAllowanceUSD 是官方 GOAT 页面（docs/plans/goat）列出的
// 每模型月度美元额度。key 为上游 API 模型名的归一化形式（小写、`_`→`-`）。
// GOAT 的月度 credit 面额固定为 70，因此某模型 1 credit 的美元价值 =
// 该模型额度 / 70（例如 DeepSeek V4.1 Flash：100/70 ≈ $1.4286，于是
// 14 credits = $20、35 credits = $50、70 credits = $100，与官方文档的
// "$20 / $50 / $100" 三档完全一致）。
//
// 额度来自官方页面的"Monthly credits"列，可随官方谈判变动；未收录的模型
// 按"无法换算"处理（不猜额度），界面降级为不显示月度进度：额度环只留标签、
// 数值位显示 `-`，额度对话框隐藏月度卡片，credit 余额仍在余额区单独展示。
var commandGoatModelAllowanceUSD = map[string]float64{
	// $100
	"deepseek/deepseek-v4.1-flash":    100,
	"z-ai/glm-5.3-flash":              100,
	"inclusionai/ling-3.1-flash":      100,
	"inclusionai/ling-3.1-flash-1019": 100,
	// $70
	"zai-org/glm-5.2":  70,
	"zai-org/glm-5.3":  70,
	"tencent/hy3-paid": 70,
	"qwen/qwen3.8-27b": 70,
	// $60
	"deepseek/deepseek-v4-flash":        60,
	"deepseek/deepseek-v4.1-flash-fast": 60,
	"moonshotai/kimi-k2.7-code":         60,
	// $50 / $47
	"meituan/longcat-2.0":  50,
	"minimaxai/minimax-m3": 47,
	// $40
	"google/gemini-3.8-flash": 40,
	"google/gemini-3.7-flash": 40,
	// $33
	"qwen/qwen3.7-max":  33,
	"qwen/qwen3.7-plus": 33,
	"qwen/qwen3.6-plus": 33,
	// $20
	"deepseek/deepseek-v4-pro":               20,
	"deepseek/deepseek-v4-flash-fast":        20,
	"deepseek/deepseek-v4-flash-vision-exp":  20,
	"deepseek/deepseek-v4.1-flash-ultrafast": 20,
	"gpt-5.6-sol":                            20,
	"gpt-5.6-luna":                           20,
	"gpt-6-luna":                             20,
	"claude-haiku-5-5":                       20,
	"moonshotai/kimi-k3.1-pro":               20,
	"moonshotai/kimi-k3":                     20,
	"moonshotai/kimi-k2.7-code-highspeed":    20,
	"mistral/mistral-large-4":                20,
	"amazon/ergo-1.0":                        20,
	"thinkingmachines/inkling":               20,
	"thinkingmachines/inkling-small":         20,
	"thinkingmachines/inkling-2-small":       20,
	"qwen/qwen3.8-max":                       20,
	"qwen/qwen3.8-omni-flash":                20,
	"qwen/qwen3.8-max-prime":                 20,
	"qwen/qwen3.8-max-0902":                  20,
	"qwen/qwen3.8-flash":                     20,
	"tencent/hy4":                            20,
	"tencent/hy4-preview":                    20,
	"minimax/minimax-m4":                     20,
	"minimax/minimax-m3.1-flash":             20,
	"ornith/ornith-1.5-122b":                 20,
	"z-ai/glm-5.3-flashx":                    20,
	"zai-org/glm-5.2-fast":                   20,
	"xiaomi/mimo-v2.6-pro":                   20,
	"xiaomi/mimo-v2.6-flash":                 20,
	"meta/muse-ember":                        20,
	"meta/muse-spark-1.2":                    20,
	"meta/muse-spark-1.2-contributor":        20,
	"meta/muse-spark-1.3":                    20,
	"meta/muse-spark-1.3-contributor":        20,
	"meta/muse-spark-open":                   20,
	"xai/grok-4.5":                           20,
	"xai/grok-4.6":                           20,
	"xai/grok-4.7":                           20,
	"stepfun/step-5":                         20,
	"stepfun/step-3.7-flash":                 20,
	"stepfun/step-3.5-flash":                 20,
	"nvidia/nemotron-3-ultra-550b-a55b":      20,
	"nvidia/nemotron-3.5-super-vl":           20,
	// $15
	"qwen/qwen4-max":                  15,
	"tencent/hy4-flash":               15,
	"thinkingmachines/inkling-2-mini": 15,
	"zai-org/glm-5.4":                 15,
	"subquadratic/subq-savant-1.4":    15,
	// $10
	"claude-sonnet-5-5":               10,
	"xiaomi/mimo-v2.6-pro-ultraspeed": 10,
}

// commandGoNormalizeModelName 归一化模型名用于额度表查找（与渠道配置的
// 大小写、下划线风格无关）。
func commandGoNormalizeModelName(name string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(name), "_", "-"))
}

// commandGoCreditUSDValue 返回 GOAT 套餐下 1 credit 的美元价值，以及命中的
// 模型名。仅 individual-goat 生效；其它套餐、空模型列表或无命中模型时
// ok=false，调用方应保持 credit 原值而不是编造额度。
//
// 多个模型同时命中额度表时取列表中的第一个命中项（见
// CommandChannelUSDModelCandidates 的顺序约定），因此多模型渠道展示的是
// 「首个命中模型的月度额度」，不是该渠道所有模型额度之和。
func commandGoCreditUSDValue(planID string, models []string) (usdPerCredit float64, model string, ok bool) {
	info, known := commandcodePlanInfo(planID)
	if !known || info.Name != "GOAT" {
		return 0, "", false
	}
	for _, name := range models {
		allowance, hit := commandGoatModelAllowanceUSD[commandGoNormalizeModelName(name)]
		if !hit || allowance <= 0 {
			continue
		}
		return allowance / commandGoatMonthlyCredits, name, true
	}
	return 0, "", false
}

// CommandChannelUSDModelCandidates 返回用于额度换算的候选模型名：渠道模型
// 列表在前，模型映射的解析目标在后（映射目标才是实际上游计费模型）。
// 顺序保证额度表命中以渠道显式配置的模型优先；映射目标按源模型名排序后
// 追加，避免 Go map 遍历顺序让同一渠道的月度额度在不同请求间跳动。
//
// 换算侧只取第一个命中额度表的候选（见 commandGoCreditUSDValue），所以多模型
// 渠道展示的是「首个命中模型的月度额度」，不是该渠道所有模型额度之和。
func CommandChannelUSDModelCandidates(channel *model.Channel) []string {
	if channel == nil {
		return nil
	}
	models := channel.GetModels()
	candidates := make([]string, 0, len(models))
	for _, name := range models {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			candidates = append(candidates, trimmed)
		}
	}
	mapping := make(map[string]string)
	if raw := strings.TrimSpace(channel.GetModelMapping()); raw != "" {
		if common.UnmarshalJsonStr(raw, &mapping) == nil {
			sources := make([]string, 0, len(mapping))
			for sourceModel := range mapping {
				sources = append(sources, sourceModel)
			}
			sort.Strings(sources)
			for _, sourceModel := range sources {
				target := strings.TrimSpace(model.ResolveCommandModel(channel, sourceModel))
				if target != "" {
					candidates = append(candidates, target)
				}
			}
		}
	}
	return candidates
}

// CommandcodeUSDWindow 是滚动窗口的美元等值（展示用）。
type CommandcodeUSDWindow struct {
	UsedUSD float64 `json:"used_usd"`
	CapUSD  float64 `json:"cap_usd"`
}

// CommandcodeMonthlyUSDWindow 是月度窗口的美元等值（展示用）。
type CommandcodeMonthlyUSDWindow struct {
	UsedUSD      float64 `json:"used_usd"`
	CapUSD       float64 `json:"cap_usd"`
	RemainingUSD float64 `json:"remaining_usd"`
}

// CommandcodeUSDConversion 是把 credit 口径换算成美元口径的结果。每次额度
// 查询/刷新时由 AttachCommandcodeUSDConversion 填入，仅在 GOAT 且渠道模型
// 命中额度表时存在。
type CommandcodeUSDConversion struct {
	Model        string                       `json:"model"`
	USDPerCredit float64                      `json:"usd_per_credit"`
	Monthly      *CommandcodeMonthlyUSDWindow `json:"monthly,omitempty"`
	FiveHour     *CommandcodeUSDWindow        `json:"five_hour,omitempty"`
	Weekly       *CommandcodeUSDWindow        `json:"weekly,omitempty"`
}

// commandGoClamp 把数值夹到 [0, cap]（cap<=0 时只保证非负）。
func commandGoClamp(value, cap float64) float64 {
	if value < 0 || value != value {
		return 0
	}
	if cap > 0 && value > cap {
		return cap
	}
	return value
}

// AttachCommandcodeUSDConversion 按渠道当前模型列表把 credit 口径的额度换算
// 成美元口径，写入 report.USD。无法换算（非 GOAT、模型未收录、缺
// monthlyCredits）时保持 report.USD 为 nil，调用方不得用 USD 与 credit 相减。
func AttachCommandcodeUSDConversion(report *CommandcodeQuotaReport, models []string) {
	if report == nil || report.Credits == nil || report.Plan == nil {
		return
	}
	usdPerCredit, model, ok := commandGoCreditUSDValue(report.Plan.PlanID, models)
	if !ok {
		return
	}
	credits := report.Credits
	conversion := &CommandcodeUSDConversion{Model: model, USDPerCredit: usdPerCredit}

	toUSDWindow := func(window *CommandcodeWindow) *CommandcodeUSDWindow {
		if window == nil || window.Cap <= 0 {
			return nil
		}
		capUSD := window.Cap * usdPerCredit
		return &CommandcodeUSDWindow{
			UsedUSD: commandGoClamp(window.Used*usdPerCredit, capUSD),
			CapUSD:  capUSD,
		}
	}
	conversion.FiveHour = toUSDWindow(credits.FiveHour)
	conversion.Weekly = toUSDWindow(credits.Weekly)

	if credits.MonthlyCredits != nil {
		capUSD := commandGoatMonthlyCredits * usdPerCredit
		remainingUSD := commandGoClamp(*credits.MonthlyCredits, commandGoatMonthlyCredits) * usdPerCredit
		conversion.Monthly = &CommandcodeMonthlyUSDWindow{
			CapUSD:       capUSD,
			RemainingUSD: remainingUSD,
			UsedUSD:      commandGoClamp(capUSD-remainingUSD, capUSD),
		}
	}
	if conversion.Monthly == nil && conversion.FiveHour == nil && conversion.Weekly == nil {
		return
	}
	report.USD = conversion
}

// CommandcodeWindow 是一条滚动额度窗口（服务端原始 used/cap）。
type CommandcodeWindow struct {
	Used     float64 `json:"used"`
	Cap      float64 `json:"cap"`
	Exceeded bool    `json:"exceeded"`
	ResetAt  int64   `json:"reset_at"` // epoch 毫秒，0 表示未知
}

// CommandcodeCredits 是 billing/credits 的归一化结果。
type CommandcodeCredits struct {
	MonthlyCredits   *float64           `json:"monthly_credits"`
	PurchasedCredits *float64           `json:"purchased_credits"`
	FreeCredits      *float64           `json:"free_credits"`
	Limited          bool               `json:"limited"`
	Exceeded         string             `json:"exceeded"` // 服务端指出的拦截窗口："fiveHour"/"weekly"/""
	BelowThreshold   bool               `json:"below_threshold"`
	CreditThreshold  *float64           `json:"credit_threshold"`
	FiveHour         *CommandcodeWindow `json:"five_hour,omitempty"`
	Weekly           *CommandcodeWindow `json:"weekly,omitempty"`
}

// CommandcodePlan 是 billing/subscriptions 的归一化结果。
type CommandcodePlan struct {
	PlanID             string          `json:"plan_id"`
	Name               string          `json:"name"`
	Status             string          `json:"status"`
	MonthlyCredits     *float64        `json:"monthly_credits"` // 已知套餐才有，未知套餐为 null
	CurrentPeriodStart int64           `json:"current_period_start"`
	CurrentPeriodEnd   int64           `json:"current_period_end"`
	CancelAtPeriodEnd  bool            `json:"cancel_at_period_end"`
	PendingPhase       json.RawMessage `json:"pending_phase,omitempty"`
}

// CommandcodeUsageSummary 是 usage/summary 的归一化结果（账期累计聚合）。
type CommandcodeUsageSummary struct {
	TotalCount     int64    `json:"total_count"`
	TotalCost      float64  `json:"total_cost"`
	AverageCost    *float64 `json:"average_cost"`
	SuccessRate    float64  `json:"success_rate"`
	CompletedCount int64    `json:"completed_count"`
	FailedCount    int64    `json:"failed_count"`
	TotalTokensIn  float64  `json:"total_tokens_in"`
	TotalTokensOut float64  `json:"total_tokens_out"`
	TotalCredits   float64  `json:"total_credits"`
	PeriodBasis    string   `json:"period_basis"`
}

// CommandcodeQuotaReport 是一次额度查询的聚合结果。
type CommandcodeQuotaReport struct {
	Account *CommandcodeAccount      `json:"account,omitempty"`
	Credits *CommandcodeCredits      `json:"credits,omitempty"`
	Plan    *CommandcodePlan         `json:"plan,omitempty"`
	Usage   *CommandcodeUsageSummary `json:"usage,omitempty"`
	// USD 是按渠道模型换算出的美元等值；无法换算时为 nil（不编造额度）。
	USD      *CommandcodeUSDConversion `json:"usd,omitempty"`
	Failures []string                  `json:"failures,omitempty"`
}

// CommandcodeAccount 是 whoami 的归一化结果。
type CommandcodeAccount struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	UserName string `json:"user_name"`
}

type commandcodeHTTPIface interface {
	Do(req *http.Request) (*http.Response, error)
}

// FetchCommandcodeQuotaReport 查询 Command Code 账号额度。
// origin 是上游站点根（如 https://api.commandcode.ai），由控制器从渠道
// BaseURL 推导；apiKey 使用渠道密钥。任一端点失败不中断整体，仅在
// Failures 中记录；全部失败才返回错误。
func FetchCommandcodeQuotaReport(ctx context.Context, client commandcodeHTTPIface, origin, apiKey string) (*CommandcodeQuotaReport, error) {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	if origin == "" {
		return nil, fmt.Errorf("commandcode origin is required")
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, fmt.Errorf("commandcode api key is required")
	}
	if client == nil {
		client = http.DefaultClient
	}

	report := &CommandcodeQuotaReport{}
	failures := make([]string, 0, 4)
	fail := func(section, format string, args ...interface{}) {
		failures = append(failures, section+": "+fmt.Sprintf(format, args...))
	}

	// 1) whoami：账户身份 + orgId。401/403 在此短路 = 密钥无效。
	orgID := ""
	body, status, err := commandcodeGet(ctx, client, origin, "/alpha/whoami", apiKey)
	if err != nil {
		fail("whoami", "%v", err)
	} else if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, fmt.Errorf("密钥被拒（HTTP %d），请确认渠道密钥为有效的 commandcode.ai 密钥", status)
	} else if status >= 300 {
		fail("whoami", "HTTP %d", status)
	} else {
		var payload struct {
			User map[string]interface{} `json:"user"`
			Org  map[string]interface{} `json:"org"`
			Data struct {
				User map[string]interface{} `json:"user"`
				Org  map[string]interface{} `json:"org"`
			} `json:"data"`
		}
		if err := common.Unmarshal(body, &payload); err == nil {
			user := payload.User
			org := payload.Org
			if user == nil {
				user = payload.Data.User
				org = payload.Data.Org
			}
			if user != nil {
				report.Account = &CommandcodeAccount{
					ID:       commandcodeStr(user["id"]),
					Name:     commandcodeStr(user["name"]),
					UserName: commandcodeFirstStr(user["userName"], user["username"]),
				}
			}
			if org != nil {
				orgID = commandcodeStr(org["id"])
			}
		} else {
			fail("whoami", "%v", err)
		}
	}

	// 2) billing/credits：余额 + 5h/周窗口（核心数据）。
	planIDFallback := ""
	body, status, err = commandcodeGet(ctx, client, origin, "/alpha/billing/credits", apiKey)
	if err != nil {
		fail("billing/credits", "%v", err)
	} else if status >= 300 {
		fail("billing/credits", "HTTP %d", status)
	} else {
		var payload map[string]interface{}
		if err := common.Unmarshal(body, &payload); err == nil {
			credits, _ := payload["credits"].(map[string]interface{})
			wl, _ := payload["windowLimits"].(map[string]interface{})
			if credits == nil || wl == nil {
				if data, ok := payload["data"].(map[string]interface{}); ok {
					if credits == nil {
						credits, _ = data["credits"].(map[string]interface{})
					}
					if wl == nil {
						wl, _ = data["windowLimits"].(map[string]interface{})
					}
				}
			}
			if credits != nil || wl != nil {
				creditsReport := &CommandcodeCredits{
					MonthlyCredits:   commandcodeNum(credits["monthlyCredits"], credits["monthly_credits"]),
					PurchasedCredits: commandcodeNum(credits["purchasedCredits"], credits["purchased_credits"]),
					FreeCredits:      commandcodeNum(credits["freeCredits"], credits["free_credits"]),
					Limited:          commandcodeBool(wl["limited"]),
					Exceeded:         commandcodeStr(wl["exceeded"]),
					BelowThreshold:   commandcodeBool(credits["belowThreshold"]),
					CreditThreshold:  commandcodeNum(credits["creditThreshold"]),
				}
				creditsReport.FiveHour = commandcodeNormalizeWindow(commandcodePickWindow(wl, "fiveHour", "five_hour", "rolling5h", "5h"))
				creditsReport.Weekly = commandcodeNormalizeWindow(commandcodePickWindow(wl, "weekly", "week"))
				report.Credits = creditsReport
				planIDFallback = commandcodeFirstStr(credits["planId"], credits["plan_id"])
			}
		} else {
			fail("billing/credits", "%v", err)
		}
	}

	// 3) billing/subscriptions：套餐与账期（失败时用 credits 里的 planId 兜底）。
	subPath := "/alpha/billing/subscriptions"
	if orgID != "" {
		subPath += "?orgId=" + url.QueryEscape(orgID)
	}
	body, status, err = commandcodeGet(ctx, client, origin, subPath, apiKey)
	subscriptionOK := false
	var subData map[string]interface{}
	if err != nil {
		fail("billing/subscriptions", "%v", err)
	} else if status >= 300 {
		fail("billing/subscriptions", "HTTP %d", status)
	} else {
		var payload struct {
			Data         map[string]interface{} `json:"data"`
			Subscription map[string]interface{} `json:"subscription"`
		}
		if err := common.Unmarshal(body, &payload); err == nil {
			subData = payload.Data
			if subData == nil {
				subData = payload.Subscription
			}
			subscriptionOK = true
		} else {
			fail("billing/subscriptions", "%v", err)
		}
	}
	planID := ""
	if subscriptionOK {
		planID = commandcodeFirstStr(subData["planId"], subData["plan_id"])
	}
	if planID == "" {
		planID = planIDFallback
	}
	if subData != nil || planID != "" {
		info, known := commandcodePlanInfo(planID)
		plan := &CommandcodePlan{
			PlanID:             planID,
			Name:               planID,
			Status:             commandcodeStr(subData["status"]),
			CurrentPeriodStart: commandcodeEpochMs(subData["currentPeriodStart"], subData["current_period_start"]),
			CurrentPeriodEnd:   commandcodeEpochMs(subData["currentPeriodEnd"], subData["current_period_end"]),
			CancelAtPeriodEnd:  commandcodeBool(subData["cancelAtPeriodEnd"]),
		}
		if raw, hasPending := subData["pendingPhase"]; hasPending && raw != nil {
			if rawJSON, err := common.Marshal(raw); err == nil {
				plan.PendingPhase = rawJSON
			}
		}
		if known {
			plan.Name = info.Name
			monthly := info.MonthlyCredits
			plan.MonthlyCredits = &monthly
		}
		if subData == nil && planID == "" {
			plan = nil
		}
		if plan != nil {
			report.Plan = plan
		}
	}

	// 4) usage/summary：账期累计聚合。
	body, status, err = commandcodeGet(ctx, client, origin, "/alpha/usage/summary", apiKey)
	if err != nil {
		fail("usage/summary", "%v", err)
	} else if status >= 300 {
		fail("usage/summary", "HTTP %d", status)
	} else {
		var payload struct {
			Data map[string]interface{} `json:"data"`
		}
		if err := common.Unmarshal(body, &payload); err == nil {
			u := payload.Data
			if u == nil {
				var direct map[string]interface{}
				_ = common.Unmarshal(body, &direct)
				u = direct
			}
			if u != nil {
				report.Usage = &CommandcodeUsageSummary{
					TotalCount:     int64(commandcodeFloat(u["totalCount"])),
					TotalCost:      commandcodeFloat(u["totalCost"]),
					AverageCost:    commandcodeNum(u["averageCost"]),
					SuccessRate:    commandcodeFloat(u["successRate"]),
					CompletedCount: int64(commandcodeFloat(u["completedCount"])),
					FailedCount:    int64(commandcodeFloat(u["failedCount"])),
					TotalTokensIn:  commandcodeFloat(u["totalTokensIn"]),
					TotalTokensOut: commandcodeFloat(u["totalTokensOut"]),
					TotalCredits:   commandcodeFloat(u["totalCredits"]),
					PeriodBasis:    commandcodeStr(u["periodBasis"]),
				}
			}
		} else {
			fail("usage/summary", "%v", err)
		}
	}

	if len(failures) > 0 {
		report.Failures = failures
	}
	if report.Account == nil && report.Credits == nil && report.Plan == nil {
		return nil, fmt.Errorf("所有 commandcode.ai 端点均无法访问：%s", strings.Join(failures, "; "))
	}
	return report, nil
}

// commandcodeGet 发起一次上游 GET；返回响应体与状态码。
func commandcodeGet(ctx context.Context, client commandcodeHTTPIface, origin, path, apiKey string) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, commandcodeFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+path, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", commandcodeUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

func commandcodePickWindow(wl map[string]interface{}, names ...string) map[string]interface{} {
	for _, name := range names {
		if w, ok := wl[name].(map[string]interface{}); ok {
			return w
		}
	}
	return nil
}

// commandcodeNormalizeWindow 防御性归一窗口对象：兼容 used/usage/usedCredits、
// cap/limit/capCredits、exceeded 缺省时用 used>=cap 推导。
func commandcodeNormalizeWindow(raw map[string]interface{}) *CommandcodeWindow {
	if raw == nil {
		return nil
	}
	used := commandcodeFirstFloat(raw["used"], raw["usage"], raw["usedCredits"], raw["used_credits"])
	cap := commandcodeFirstFloat(raw["cap"], raw["limit"], raw["capCredits"])
	exceeded := commandcodeBool(raw["exceeded"])
	if !exceeded && cap > 0 && used >= cap {
		exceeded = true
	}
	return &CommandcodeWindow{
		Used:     used,
		Cap:      cap,
		Exceeded: exceeded,
		ResetAt:  commandcodeEpochMs(raw["resetAt"], raw["reset_at"], raw["resetsAt"]),
	}
}

var commandcodeNumberPattern = regexp.MustCompile(`^-?\d+(?:\.\d+)?$`)

func commandcodeFloat(v interface{}) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case string:
		trimmed := strings.TrimSpace(n)
		if commandcodeNumberPattern.MatchString(trimmed) {
			if f, err := strconv.ParseFloat(trimmed, 64); err == nil {
				return f
			}
		}
	}
	return 0
}

func commandcodeNum(values ...interface{}) *float64 {
	for _, v := range values {
		switch n := v.(type) {
		case float64:
			if !isNaN(n) {
				out := n
				return &out
			}
		}
	}
	return nil
}

func isNaN(f float64) bool { return f != f }

func commandcodeFirstFloat(values ...interface{}) float64 {
	for _, v := range values {
		switch n := v.(type) {
		case float64:
			return n
		}
	}
	return 0
}

func commandcodeStr(v interface{}) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func commandcodeFirstStr(values ...interface{}) string {
	for _, v := range values {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func commandcodeBool(v interface{}) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return strings.EqualFold(b, "true")
	}
	return false
}

// commandcodeEpochMs 兼容 epoch 毫秒/秒与 ISO 字符串，返回 epoch 毫秒。
func commandcodeEpochMs(values ...interface{}) int64 {
	for _, v := range values {
		switch t := v.(type) {
		case float64:
			if t <= 0 {
				continue
			}
			if t < 1e12 {
				return int64(t * 1000)
			}
			return int64(t)
		case string:
			if trimmed := strings.TrimSpace(t); trimmed != "" {
				if parsed, err := time.Parse(time.RFC3339, trimmed); err == nil {
					return parsed.UnixMilli()
				}
			}
		}
	}
	return 0
}

// CommandcodeOriginFromBaseURL 从渠道 BaseURL 推导上游站点根。
// 渠道默认 BaseURL 为 https://api.commandcode.ai/provider/v1，而额度端点
// 挂在站点根的 /alpha/* 下，因此只保留 scheme://host；解析失败时回退默认。
func CommandcodeOriginFromBaseURL(baseURL string) string {
	trimmed := strings.TrimSpace(baseURL)
	if trimmed == "" {
		return CommandcodeDefaultOrigin
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return CommandcodeDefaultOrigin
	}
	return parsed.Scheme + "://" + parsed.Host
}
