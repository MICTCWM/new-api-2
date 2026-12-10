package model

import (
	"strconv"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/performance_setting"
	"github.com/stretchr/testify/require"
)

// options 表里的 performance_setting.* 键必须能真正改到准入上限。
// 这覆盖了线上不需要重建镜像的调参路径：
//
//	UPDATE options SET value='500' WHERE `key`='performance_setting.admission_max_per_user';
//
// 重启（或等待 SyncOptions 周期）后 loadOptionsFromDatabase 会走
// updateOptionMap -> handleConfigUpdate -> performance_setting.UpdateAndSync。
func TestPerformanceSettingOptionAppliesAdmissionLimits(t *testing.T) {
	t.Setenv("ADMISSION_MAX_PER_USER", "")
	t.Setenv("ADMISSION_MAX_CONCURRENT", "")

	// 生产环境已由 InitOptionMap 初始化；单元测试里补一个 map，
	// 否则 updateOptionMap 写 common.OptionMap 时会 panic。
	common.OptionMapRWMutex.Lock()
	if common.OptionMap == nil {
		common.OptionMap = make(map[string]string)
	}
	common.OptionMapRWMutex.Unlock()

	originPerUser := performance_setting.GetPerformanceSetting().AdmissionMaxPerUser
	originMaxConcurrent := performance_setting.GetPerformanceSetting().AdmissionMaxConcurrent
	t.Cleanup(func() {
		require.NoError(t, updateOptionMap("performance_setting.admission_max_per_user", strconv.Itoa(originPerUser)))
		require.NoError(t, updateOptionMap("performance_setting.admission_max_concurrent", strconv.Itoa(originMaxConcurrent)))
	})

	require.NoError(t, updateOptionMap("performance_setting.admission_max_per_user", "123"))
	require.NoError(t, updateOptionMap("performance_setting.admission_max_concurrent", "4567"))

	cfg := common.GetPerformanceMonitorConfig()
	require.Equal(t, 123, cfg.AdmissionMaxPerUser)
	require.Equal(t, 4567, cfg.AdmissionMaxConcurrent)
}
