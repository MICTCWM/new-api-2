package performance_setting

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/require"
)

// 默认准入上限必须允许正常突发流量：旧默认 32（单用户）/256（单实例）
// 会在 200 并发时把请求塞进等待队列，表现为首字 6~7 秒。
func TestDefaultAdmissionLimitsAllowBurst(t *testing.T) {
	require.True(t, performanceSetting.AdmissionEnabled)
	require.Equal(t, 1500, performanceSetting.AdmissionMaxConcurrent)
	require.Equal(t, 1500, performanceSetting.AdmissionMaxPerUser)
}

// 环境变量优先于配置默认值/数据库值，便于改 env 重启后即时调整上限。
func TestSyncToCommonPrefersEnvOverSetting(t *testing.T) {
	t.Setenv("ADMISSION_ENABLED", "true")
	t.Setenv("ADMISSION_MAX_CONCURRENT", "4321")
	t.Setenv("ADMISSION_WAITING_ROOM", "999")
	t.Setenv("ADMISSION_MAX_PER_USER", "77")

	syncToCommon()

	cfg := common.GetPerformanceMonitorConfig()
	require.True(t, cfg.AdmissionEnabled)
	require.Equal(t, 4321, cfg.AdmissionMaxConcurrent)
	require.Equal(t, 999, cfg.AdmissionWaitingRoom)
	require.Equal(t, 77, cfg.AdmissionMaxPerUser)
}

// 环境变量可以彻底关闭准入排队（admission_enabled=false）。
func TestSyncToCommonCanDisableAdmissionByEnv(t *testing.T) {
	t.Setenv("ADMISSION_ENABLED", "false")
	syncToCommon()

	require.False(t, common.GetPerformanceMonitorConfig().AdmissionEnabled)
}
