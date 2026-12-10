// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package helper

import (
	"math/rand"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
)

const (
	// FastFirstTokenMinDelay / FastFirstTokenMaxDelay 是「快速首字」的注入窗口，
	// 从请求开始时间（info.StartTime）起算，在窗口内随机取一个时间点。
	FastFirstTokenMinDelay = 500 * time.Millisecond
	FastFirstTokenMaxDelay = 1400 * time.Millisecond
	// fastFirstTokenWordSuffix 让占位词与上游真实思考的第一个 token 之间留出空格，
	// 否则会出现 "The"+"我们需要" 这种粘连。
	fastFirstTokenWordSuffix = " "
)

type fastFirstTokenWord struct {
	text   string
	weight int64
}

// fastFirstTokenWordTable 是首个思考单词的历史分布（按有效思考请求数加权），
// 顺序即出现概率从高到低。占位词直接按该分布抽取，避免所有请求都以同一个词开头。
var fastFirstTokenWordTable = []fastFirstTokenWord{
	{"The", 7223},
	{"Now", 5434},
	{"Let", 4583},
	{"Interesting", 2876},
	{"So", 1445},
	{"No", 1287},
	{"Good", 1002},
	{"User", 973},
	{"I", 961},
	{"All", 853},
	{"Key", 764},
	{"Confirmed", 677},
	{"Excellent", 677},
	{"This", 611},
	{"Very", 490},
	{"We", 480},
	{"Important", 446},
	{"Wait", 381},
	{"Need", 373},
	{"There's", 369},
}

// 测试钩子：替换随机源即可得到确定性的词与延迟。
var (
	fastFirstTokenRandInt63n = rand.Int63n
	fastFirstTokenNow        = time.Now
)

// FastFirstTokenWordTotal 返回词表权重总和。
func FastFirstTokenWordTotal() int64 {
	var total int64
	for _, word := range fastFirstTokenWordTable {
		total += word.weight
	}
	return total
}

// PickFastFirstTokenWord 按词表权重抽一个占位词。
func PickFastFirstTokenWord() string {
	total := FastFirstTokenWordTotal()
	if total <= 0 {
		return fastFirstTokenWordTable[0].text
	}
	r := fastFirstTokenRandInt63n(total)
	if r < 0 {
		r = -r
	}
	var acc int64
	for _, word := range fastFirstTokenWordTable {
		acc += word.weight
		if r < acc {
			return word.text
		}
	}
	return fastFirstTokenWordTable[len(fastFirstTokenWordTable)-1].text
}

// PickFastFirstTokenDelay 在 [FastFirstTokenMinDelay, FastFirstTokenMaxDelay]
// 内随机一个注入延迟，精确到毫秒。
func PickFastFirstTokenDelay() time.Duration {
	span := int64(FastFirstTokenMaxDelay - FastFirstTokenMinDelay)
	offset := fastFirstTokenRandInt63n(span + 1)
	if offset < 0 {
		offset = -offset
	}
	return FastFirstTokenMinDelay + time.Duration(offset%(span+1))
}

// FastFirstTokenEligible 判断本次请求是否适用「快速首字」。只做 chat 型流式：
// 客户端必须是非假飞流的流式 chat 请求，且响应协议是 OpenAI chat。
func FastFirstTokenEligible(c *gin.Context, info *relaycommon.RelayInfo) bool {
	if c == nil || info == nil {
		return false
	}
	if !info.IsStream || info.FakeNonStream {
		return false
	}
	// RelayInfo 通过内嵌 *ChannelMeta 暴露渠道设置；未初始化时按未开启处理。
	if info.ChannelMeta == nil || !info.ChannelOtherSettings.FastFirstTokenEnabled {
		return false
	}
	// 只做 chat 型：Claude / Responses / Gemini 等客户端协议一律不注入。
	if info.RelayFormat != types.RelayFormatOpenAI {
		return false
	}
	if info.RelayMode != relayconstant.RelayModeChatCompletions {
		return false
	}
	// Command 渠道隐藏思考时，出站钩子会把思考字段整体剥离，注入的思考首字对
	// 下游不可见，等于白做，直接不启用。
	if service.ShouldHideCommandThinking(c) {
		return false
	}
	// 音频模型的首帧语义不同（内容在 audio 字段），不注入思考首字。
	if info.ChannelMeta != nil && strings.Contains(strings.ToLower(info.UpstreamModelName), "audio") {
		return false
	}
	return true
}

// PrepareFastFirstToken 为本次 chat 流式尝试安装「快速首字」状态，并挂到
// info.FastFirstToken 上供 StreamScannerHandler 调度、供日志读取是否真的注入。
// writeWord 为 nil 时使用默认写入器（直接写一个 chat chunk，走出站改写钩子）。
// 不适用时返回 nil，且不会改动 info。
//
// 幂等：同一请求内重复调用只更新写入器，不会重新抽词或重新计时。入口层先装一次
// 默认写入器覆盖所有上游渠道类型，具体 adaptor 再换上自己的写入器。
func PrepareFastFirstToken(c *gin.Context, info *relaycommon.RelayInfo, writeWord func(*gin.Context) error) *relaycommon.FastFirstTokenState {
	if info != nil && info.FastFirstToken != nil {
		if writeWord != nil {
			info.FastFirstToken.SetWriter(writeWord)
		}
		return info.FastFirstToken
	}
	if !FastFirstTokenEligible(c, info) {
		return nil
	}
	word := PickFastFirstTokenWord()
	delay := PickFastFirstTokenDelay()
	startTime := info.StartTime
	if startTime.IsZero() {
		startTime = fastFirstTokenNow()
	}
	state := relaycommon.NewFastFirstTokenState(word, startTime.Add(delay))
	if writeWord == nil {
		writeWord = func(ctx *gin.Context) error {
			return ObjectDataImmediate(ctx, BuildFastFirstTokenChunk(ctx, info, state))
		}
	}
	state.SetWriter(writeWord)
	info.FastFirstToken = state
	return state
}

// BuildFastFirstTokenChunk 组装占位首帧。形状与上游首个 chat chunk 保持一致：
// 只带 role + 空的 content + 一个思考词，不含 usage / finish_reason。
// id/model/created 优先复用已观测到的上游首帧，保证下游按 id 聚合时仍是同一条消息。
func BuildFastFirstTokenChunk(c *gin.Context, info *relaycommon.RelayInfo, state *relaycommon.FastFirstTokenState) *dto.ChatCompletionsStreamResponse {
	var (
		word    string
		id      string
		model   string
		created int64
	)
	if state != nil {
		word = state.Word()
		id, created, model = state.ChatChunkMeta()
	}
	if id == "" {
		// 未观测到上游首帧时，用网关的请求号构造 chatcmpl id：与
		// Claude/Responses → Chat 转换路径使用的 id 形态一致，避免出现空 id。
		id = GetResponseID(c)
		if id == "" || id == "chatcmpl-" {
			id = "chatcmpl-" + strings.ToLower(common.GetRandomString(24))
		}
	}
	if created == 0 {
		created = fastFirstTokenNow().Unix()
	}
	if model == "" && info != nil {
		model = info.OriginModelName
	}
	if word == "" {
		word = fastFirstTokenWordTable[0].text
	}
	reasoning := word + fastFirstTokenWordSuffix
	content := ""
	return &dto.ChatCompletionsStreamResponse{
		Id:      id,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   model,
		Choices: []dto.ChatCompletionsStreamResponseChoice{
			{
				Index: 0,
				Delta: dto.ChatCompletionsStreamResponseChoiceDelta{
					Role:             "assistant",
					Content:          &content,
					ReasoningContent: &reasoning,
				},
			},
		},
	}
}
