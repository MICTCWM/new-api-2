package commandgo

import (
	"testing"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type relayReportCall struct {
	baseURL  string
	apiKey   string
	proxy    string
	settings dto.ChannelSettings
}

func captureRelayReports(t *testing.T) *[]relayReportCall {
	t.Helper()
	calls := &[]relayReportCall{}
	previous := relayInitReporter
	relayInitReporter = func(baseURL, apiKey, proxy string, settings dto.ChannelSettings) {
		*calls = append(*calls, relayReportCall{baseURL: baseURL, apiKey: apiKey, proxy: proxy, settings: settings})
	}
	t.Cleanup(func() { relayInitReporter = previous })
	return calls
}

// Command (62) and Command Go (63) both report through this entry point, so it
// must always target the alpha root - never a channel's provider/v1 BaseURL -
// and must forward the channel's proxy settings so reports follow the relay route.
func TestEnsureInitializedForRelayReportsThroughAlphaRoot(t *testing.T) {
	const key = "user_relay_report_alpha_01"
	calls := captureRelayReports(t)

	info := &relaycommon.RelayInfo{
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType:    constant.ChannelTypeCommand,
			ChannelSetting: dto.ChannelSettings{Proxy: "http://127.0.0.1:7890"},
		},
	}
	EnsureInitializedForRelay(info, key)

	require.Len(t, *calls, 1)
	call := (*calls)[0]
	assert.Equal(t, BaseURL, call.baseURL)
	assert.NotContains(t, call.baseURL, "/provider/v1")
	assert.Equal(t, key, call.apiKey)
	assert.Equal(t, "http://127.0.0.1:7890", call.proxy)
	assert.Equal(t, "http://127.0.0.1:7890", call.settings.Proxy)
}

// Channel tests and requests without channel metadata must never start a report:
// they would otherwise mutate the account's shared report lifecycle.
func TestEnsureInitializedForRelaySkipsChannelTestsAndMetaLessRequests(t *testing.T) {
	tests := []struct {
		name string
		info *relaycommon.RelayInfo
	}{
		{name: "channel test", info: &relaycommon.RelayInfo{IsChannelTest: true, ChannelMeta: &relaycommon.ChannelMeta{}}},
		{name: "no channel meta", info: &relaycommon.RelayInfo{}},
		{name: "nil info", info: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := captureRelayReports(t)
			EnsureInitializedForRelay(tt.info, "user_relay_report_skip_01")
			assert.Empty(t, *calls)
		})
	}
}
