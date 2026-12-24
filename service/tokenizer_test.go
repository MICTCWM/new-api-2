package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tiktoken-go/tokenizer"
	"github.com/tiktoken-go/tokenizer/codec"
)

func TestExactBPECount(t *testing.T) {
	long := "hello" + strings.Repeat(" hello", 120000)
	for _, model := range []string{"gpt-4o-mini", "gpt-4"} {
		t.Run(model, func(t *testing.T) {
			enc := getTokenEncoder(model)
			require.NotNil(t, enc)
			assert.Equal(t, 120001, CountTextToken(long, model))
			for _, text := range []string{"", "你好, world!", strings.Repeat("hello ", 800) + "\xff\xf0\x9f"} {
				want, err := enc.Count(text)
				require.NoError(t, err)
				assert.Equal(t, want, CountTextToken(text, model))
			}
			parts := []string{strings.Repeat("Answer: ", 600) + "vers", "ion 1\r", "\n工具调用"}
			want, err := enc.Count(strings.Join(parts, ""))
			require.NoError(t, err)
			assert.Equal(t, want, CountTokenInput(parts, model))
		})
	}
}

func TestExactBPEModelFallback(t *testing.T) {
	const model = "gpt-unknown-bpe-test"
	text := strings.Repeat("使用模型的默认编码器。The default encoder.\n", 128)
	fallback := codec.NewCl100kBase()
	tokenEncoderMutex.Lock()
	old := defaultTokenEncoder
	defaultTokenEncoder = fallback
	tokenEncoderMutex.Unlock()
	t.Cleanup(func() {
		tokenEncoderMutex.Lock()
		defer tokenEncoderMutex.Unlock()
		delete(tokenEncoderMap, model)
		defaultTokenEncoder = old
	})
	want, err := fallback.Count(text)
	require.NoError(t, err)
	assert.Equal(t, want, CountTextToken(text, model))

	other, err := tokenizer.Get(tokenizer.P50kBase)
	require.NoError(t, err)
	want, err = other.Count(text)
	require.NoError(t, err)
	assert.Equal(t, want, getTokenNum(other, text))
}
