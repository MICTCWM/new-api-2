package common

import "sync/atomic"

// PerformanceMonitorConfig 性能监控配置
type PerformanceMonitorConfig struct {
	Enabled         bool
	CPUThreshold    int
	MemoryThreshold int
	DiskThreshold   int

	// CPUResumeThreshold is the hysteresis lower bound: once the CPU has
	// crossed CPUThreshold the admission gate pauses new admissions until the
	// usage falls back to this value. Keeping it below CPUThreshold prevents
	// the gate from flapping around a single sample.
	CPUResumeThreshold int

	// AdmissionEnabled turns the relay admission gate on. When false the
	// gateway falls back to the historical behaviour (no queueing).
	AdmissionEnabled bool
	// AdmissionMaxConcurrent caps in-flight relay requests per instance.
	AdmissionMaxConcurrent int
	// AdmissionWaitingRoom caps how many requests may wait for a slot.
	AdmissionWaitingRoom int
	// AdmissionMaxPerUser caps in-flight relay requests per user. 0 disables
	// the per-user cap.
	AdmissionMaxPerUser int
}

var performanceMonitorConfig atomic.Value

func init() {
	// 初始化默认配置
	performanceMonitorConfig.Store(PerformanceMonitorConfig{
		Enabled:                true,
		CPUThreshold:           90,
		MemoryThreshold:        90,
		DiskThreshold:          90,
		CPUResumeThreshold:     80,
		AdmissionEnabled:       true,
		AdmissionMaxConcurrent: 256,
		AdmissionWaitingRoom:   8192,
		AdmissionMaxPerUser:    32,
	})
}

// GetPerformanceMonitorConfig 获取性能监控配置
func GetPerformanceMonitorConfig() PerformanceMonitorConfig {
	return performanceMonitorConfig.Load().(PerformanceMonitorConfig)
}

// SetPerformanceMonitorConfig 设置性能监控配置
func SetPerformanceMonitorConfig(config PerformanceMonitorConfig) {
	performanceMonitorConfig.Store(config)
	RefreshAdmissionGate()
}
