//go:build rusttoken && cgo

package service

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConnectionOutputCounterMixedRustAndGo(t *testing.T) {
	const requestID = "conn-output-mixed-rust-go"
	cleanupConnection(t, requestID)
	RegisterConnection(newTestRelayInfo(requestID, true), "alice", 100)
	record := lookupConnection(requestID)
	require.NotNil(t, record)

	var output ConnectionOutputCounter
	var text string
	for _, sample := range []struct {
		chunk string
		want  int64
	}{
		{"ver", 2},
		{"sion" + strings.Repeat("a", 32) + "1", 3}, // Rust continues the Go word.
		{"23", 3}, // Go continues the Rust number.
		{strings.Repeat("4", 40) + "@\xffabc", 8}, // Invalid UTF-8 forces a Go retry.
		{"def", 8},
		{strings.Repeat("g", 32) + "中文", 10},
	} {
		text += sample.chunk
		record.lastOutputCountAt = time.Time{}
		output.Update(requestID, text, "claude", 0)
		item := record.toItem(connectionLogNowMS())
		require.NotNil(t, item.OutputTokens)
		assert.Equal(t, sample.want, *item.OutputTokens, "chunk %q", sample.chunk)
	}
}

func TestRustTokenScanMatchesGoAcrossChunks(t *testing.T) {
	chunks := []string{
		"\u2600\u2600..",
		strings.Repeat(tokenBenchmarkChunk, 32) + "vers",
		"ion" + strings.Repeat("123", 64),
		"４²βあ한\u00a0\t∑√÷₊⨀\U0001F680\U0010FFFF\x00@/?&=;#%end",
	}
	for _, provider := range []Provider{OpenAI, Gemini, Claude, Unknown} {
		t.Run(string(provider), func(t *testing.T) {
			weights := &getMultipliers(provider).weights
			var want, got tokenEstimate
			for i, chunk := range chunks {
				want.scanGo(chunk, weights)
				require.True(t, got.scanRust(chunk, weights))
				assert.Equal(t, want, got, "chunk %d", i)
			}

			// An invalid tail must not charge the valid prefix twice on retry.
			invalid := strings.Repeat("point42 ", 12) + "\xff\xf0\x9f"
			require.False(t, got.scanRust(invalid, weights))
			require.Equal(t, want, got)
			want.scanGo(invalid, weights)
			total := got.append(invalid, provider)
			assert.Equal(t, want, got)
			assert.Equal(t, EstimateToken(provider, strings.Join(chunks, "")+invalid), total)
		})
	}
}
