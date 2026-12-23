package service

import (
	"math"
	"strings"
	"unicode"
)

// Provider 定义模型厂商大类
type Provider string

const (
	OpenAI  Provider = "openai"  // 代表 GPT-3.5, GPT-4, GPT-4o
	Gemini  Provider = "gemini"  // 代表 Gemini 1.0, 1.5 Pro/Flash
	Claude  Provider = "claude"  // 代表 Claude 3, 3.5 Sonnet
	Unknown Provider = "unknown" // 兜底默认
)

// 与 Rust 扫描器共享的词状态：0 表示分隔，1、2 分别合并连续字母和数字。
const (
	tokenSymbol = iota
	tokenWord
	tokenNumber
	tokenCJK
	tokenMath
	tokenURLDelim
	tokenAtSign
	tokenEmoji
	tokenNewline
	tokenSpace
	tokenClassCount
)

type tokenWeights [tokenClassCount]float64

type multipliers struct {
	weights tokenWeights
	BasePad int
}

var (
	geminiMultipliers = multipliers{weights: tokenWeights{
		tokenWord: 1.15, tokenNumber: 2.8, tokenCJK: 0.68, tokenSymbol: 0.38, tokenMath: 1.05,
		tokenURLDelim: 1.2, tokenAtSign: 2.5, tokenEmoji: 1.08, tokenNewline: 1.15, tokenSpace: 0.2,
	}}
	claudeMultipliers = multipliers{weights: tokenWeights{
		tokenWord: 1.13, tokenNumber: 1.63, tokenCJK: 1.21, tokenSymbol: 0.4, tokenMath: 4.52,
		tokenURLDelim: 1.26, tokenAtSign: 2.82, tokenEmoji: 2.6, tokenNewline: 0.89, tokenSpace: 0.39,
	}}
	openAIMultipliers = multipliers{weights: tokenWeights{
		tokenWord: 1.02, tokenNumber: 1.55, tokenCJK: 0.85, tokenSymbol: 0.4, tokenMath: 2.68,
		tokenURLDelim: 1.0, tokenAtSign: 2.0, tokenEmoji: 2.12, tokenNewline: 0.5, tokenSpace: 0.42,
	}}
)

func getMultipliers(p Provider) *multipliers {
	switch p {
	case Gemini:
		return &geminiMultipliers
	case Claude:
		return &claudeMultipliers
	default:
		return &openAIMultipliers
	}
}

// tokenEstimate 保留同一厂商的未取整总数和跨片段的词状态。
type tokenEstimate struct {
	sum  float64
	word uint8
}

func (s *tokenEstimate) append(text string, provider Provider) int {
	m := getMultipliers(provider)
	s.scan(text, &m.weights)
	total := math.Ceil(s.sum) + float64(m.BasePad)
	if total >= float64(math.MaxInt) {
		return math.MaxInt
	}
	if total <= 0 || math.IsNaN(total) {
		return 0
	}
	return int(total)
}

// EstimateToken 计算 Token 数量。
func EstimateToken(provider Provider, text string) int {
	var s tokenEstimate
	return s.append(text, provider)
}

func providerForModel(model string) Provider {
	model = strings.ToLower(model)
	switch {
	case strings.Contains(model, "gemini"):
		return Gemini
	case strings.Contains(model, "claude"):
		return Claude
	default:
		return OpenAI
	}
}

func EstimateTokenByModel(model, text string) int {
	if text == "" {
		return 0
	}
	return EstimateToken(providerForModel(model), text)
}

var asciiTokenClasses [unicode.MaxASCII + 1]uint8

func init() {
	for r := range asciiTokenClasses {
		asciiTokenClasses[r] = classifyRune(rune(r))
	}
}

func (s *tokenEstimate) scanGo(text string, weights *tokenWeights) {
	for _, r := range text {
		var class uint8
		if r <= unicode.MaxASCII {
			class = asciiTokenClasses[r]
		} else {
			class = classifyRune(r)
		}
		if class == tokenWord || class == tokenNumber {
			if class == s.word {
				continue
			}
			s.word = class
		} else {
			s.word = 0
		}
		s.sum += weights[class]
	}
}

func classifyRune(r rune) uint8 {
	switch r {
	case '\n', '\t':
		return tokenNewline
	case '@':
		return tokenAtSign
	case '/', ':', '?', '&', '=', ';', '#', '%':
		return tokenURLDelim
	}

	switch {
	case unicode.IsSpace(r):
		return tokenSpace
	case unicode.Is(unicode.Han, r), r >= 0x3040 && r <= 0x30FF, r >= 0xAC00 && r <= 0xD7A3:
		return tokenCJK
	case r >= 0x1F300 && r <= 0x1FAFF, r >= 0x2600 && r <= 0x27BF:
		return tokenEmoji
	case unicode.IsLetter(r):
		return tokenWord
	case unicode.IsNumber(r):
		return tokenNumber
	case r >= 0x2200 && r <= 0x22FF, r >= 0x2A00 && r <= 0x2AFF, r >= 0x1D400 && r <= 0x1D7FF:
		return tokenMath
	case r >= '¬' && r < 0x2200 && strings.ContainsRune("±×÷¬°′″‴⁺⁻⁼⁽⁾₊₋₌₍₎", r):
		return tokenMath
	default:
		return tokenSymbol
	}
}
