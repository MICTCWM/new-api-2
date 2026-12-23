package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEstimateTokenCompatibility(t *testing.T) {
	const mixed = "∑x≤10 中文\U0001F680"
	for _, tc := range []struct {
		name     string
		provider Provider
		text     string
		want     int
	}{
		{"empty", OpenAI, "", 0},
		{"openai", OpenAI, mixed, 13},
		{"gemini", Gemini, mixed, 9},
		{"claude", Claude, mixed, 18},
		{"unknown_falls_back_to_openai", Unknown, mixed, 13},
		{"word_number_switches", OpenAI, "abc123xyz45", 6},
		{"unicode_letters_numbers_and_cjk", Gemini, "caféβ٣²한カ", 6},
		{"invalid_utf8", OpenAI, "a\xff\xe4\xb8b", 4},
		{"at_and_url_delimiter", OpenAI, "a@b.co/x", 8},
		{"newline_and_tab", OpenAI, "\n\t", 1},
		// 相同字符的累加顺序会影响整数边界上的向上取整。
		{"exact_integer", Claude, "..\u2600\u2600", 6},
		{"just_above_integer", Claude, "\u2600\u2600..", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, EstimateToken(tc.provider, tc.text))
		})
	}
}

func TestEstimateTokenByModel(t *testing.T) {
	text := strings.Repeat("a", 64) + "123∑"
	assert.Equal(t, 5, EstimateTokenByModel("vendor/GeMiNi-Flash", text))
	assert.Equal(t, 8, EstimateTokenByModel("vendor/CLAUDE-sonnet", text))
	assert.Equal(t, 6, EstimateTokenByModel("unrecognized", text))
}

const tokenBenchmarkChunk = "服务端每 100ms 推送一次进度，记录 API v2 的请求数和 token 消耗。\n"

func BenchmarkEstimateToken(b *testing.B) {
	for _, tc := range []struct {
		name string
		text string
	}{
		{"Short", "Summarize this in 3 sentences."},
		{"MixedChinese", strings.Repeat(tokenBenchmarkChunk, 32)},
		{"Code", strings.Repeat("if err != nil {\n\treturn fmt.Errorf(\"GET /v1/items?id=%d: %w\", id, err)\n}\n", 32)},
		{"LongEnglish", strings.Repeat("The server streams the response while tracking the number of tokens generated. ", 128)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.text)))
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					EstimateToken(Claude, tc.text)
				}
			})
		})
	}
}

func BenchmarkEstimateTokenStreamRecount(b *testing.B) {
	text := strings.Repeat(tokenBenchmarkChunk, 32)
	b.ReportAllocs()
	// 每次操作是一条完整的流，吞吐量按新增的字节数计算。
	b.SetBytes(int64(len(text)))
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			for end := len(tokenBenchmarkChunk); end <= len(text); end += len(tokenBenchmarkChunk) {
				EstimateToken(Claude, text[:end])
			}
		}
	})
}
