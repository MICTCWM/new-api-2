//go:build rusttoken && cgo

package service

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tiktoken-go/tokenizer"
)

func TestNativeBPEMatchesCodec(t *testing.T) {
	for _, model := range []string{"gpt-4o-mini", "gpt-4"} {
		enc := getTokenEncoder(model)
		require.NotNil(t, enc)
		for _, tc := range []struct{ name, text string }{
			{"English", "The quick brown fox jumps over the lazy dog. Next paragraph:\n\n"},
			{"Chinese", "随着上下文增长，工具返回的中文、标点和换行都应精确计数。\n"},
			{"Scripts", "العَرَبِيَّة हिन्दी עברית 日本語 한국어 ภาษาไทย हिन्दीአማርኛ русский\n"},
			{"CaseAndMarks", "\u0301ABC ǅʼ中文ABC DEF中ABCd FooBarABC ΔεΓʼABC İıKſ a\u0301e\u0301\u0302ZX\n"},
			{"Contractions", "I'm I'D he'S won't WE'LL you've You'Re 'REpeat 'llama 'sTart foo’bar 'ſ\n"},
			{"Numbers", "1234567890.12-٣²Ⅷ४１２３４𐒠𐒡 𝟘９Ⅺ / 3e+10\n"},
			{"Whitespace", " \t\v\f\r\n \u0085 \u00a0foo\u2000\u2009\u2028\u2029\u202f\u3000 \r \n  \r\n   bar\t \t"},
			{"Symbols", "\x00\u200b😀👨‍👩‍👧‍👦🏳️‍🌈👍🏿⚡️✈️ \ufffd\U0010ffff///!?\r\n//\n:; #foo_42\n"},
			{"Code", "func f[T any](v T) {\r\n\tif err != nil { return fmt.Errorf(\"%w\", err) }\n}\n"},
			{"Tool", `{"type":"function_call","name":"weather","arguments":"{\"city\":\"上海\"}","id":"call_1024"}` + "\n"},
			{"SpecialAsOrdinary", "<|endoftext|><|fim_prefix|><|fim_middle|>fill<|fim_suffix|> <|endofprompt|>\n"},
			{"LongTokenRuns", strings.Repeat("a", 8193)},
			{"LongMixedRun", "a" + strings.Repeat("中文编码café", 520)},
			{"LongestSpaceToken", strings.Repeat(" ", 8321)},
			{"LongContext", "hello" + strings.Repeat(" hello", 120000)},
		} {
			t.Run(enc.GetName()+"/"+tc.name, func(t *testing.T) {
				text := strings.Repeat(tc.text, 1+(minNativeBPEBytes-1)/len(tc.text))
				want, err := enc.Count(text)
				require.NoError(t, err)
				got, native := countNativeBPE(enc, text)
				require.True(t, native, "unexpected fallback")
				assert.Equal(t, want, got)
			})
		}
	}
}

func TestNativeBPEBoundaryTransitions(t *testing.T) {
	// Vary the prefix, word and following class independently. In o200k a
	// mark can be both a prefix and part of either case-sensitive run.
	units := []string{"A", "a", "ǅ", "中", "ʼ", "\u0301", "3", "'S", "?", "/", " ", "\u2028", "\r", "\n"}
	for _, model := range []string{"gpt-4o-mini", "gpt-4"} {
		enc := getTokenEncoder(model)
		for _, first := range units {
			var corpus strings.Builder
			for _, second := range units {
				for _, third := range units {
					corpus.WriteString(first + second + third + "'Re ABC中文z.\r\n")
				}
			}
			text := corpus.String()
			want, err := enc.Count(text)
			require.NoError(t, err)
			got, ok := countNativeBPE(enc, text)
			require.True(t, ok)
			assert.Equal(t, want, got, "%s prefix %q", enc.GetName(), first)
		}
	}
}

func TestNativeBPEFallback(t *testing.T) {
	enc := getTokenEncoder("gpt-4o-mini")
	long := strings.Repeat("test", minNativeBPEBytes/4)
	for _, text := range []string{"", long[1:], long + "\xff", "\xed\xa0\x80" + long, long + "\xe4\xb8"} {
		_, ok := countNativeBPE(enc, text)
		assert.False(t, ok)
	}
	other, err := tokenizer.Get(tokenizer.R50kBase)
	require.NoError(t, err)
	_, ok := countNativeBPE(other, long)
	assert.False(t, ok)
}

func BenchmarkExactBPE(b *testing.B) {
	enc := getTokenEncoder("gpt-4o-mini")
	var mixed strings.Builder
	for i := 1; mixed.Len() < 720000; i++ {
		mixed.WriteString("\nRequest #")
		mixed.WriteString(strconv.Itoa(i))
		mixed.WriteString(": 查询订单状态，返回最新的物流信息。\n")
		mixed.WriteString(`{"type":"function_call","name":"lookup","order_id":`)
		mixed.WriteString(strconv.Itoa(i * 173))
		mixed.WriteString("}\nThe server will send the next update when the order ships.\n")
	}
	for _, tc := range []struct{ name, text string }{
		{"Hello120001", "hello" + strings.Repeat(" hello", 120000)},
		{"MixedTools", mixed.String()},
	} {
		want, err := enc.Count(tc.text)
		require.NoError(b, err)
		n, native := countNativeBPE(enc, tc.text)
		require.True(b, native)
		require.Equal(b, want, n)
		b.Run(tc.name+"/Go", func(b *testing.B) {
			b.SetBytes(int64(len(tc.text)))
			b.ReportAllocs()
			var got int
			var err error
			for b.Loop() {
				got, err = enc.Count(tc.text)
			}
			b.ReportMetric(float64(want), "tokens/op")
			require.NoError(b, err)
			require.Equal(b, want, got)
		})
		b.Run(tc.name+"/Rust", func(b *testing.B) {
			b.SetBytes(int64(len(tc.text)))
			b.ReportAllocs()
			var got int
			for b.Loop() {
				got = getTokenNum(enc, tc.text)
			}
			b.ReportMetric(float64(want), "tokens/op")
			require.Equal(b, want, got)
		})
	}
}
