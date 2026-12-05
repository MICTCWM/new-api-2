package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/gin-gonic/gin"
)

func withAdmissionConfig(t *testing.T, cfg common.PerformanceMonitorConfig) {
	t.Helper()
	previous := common.GetPerformanceMonitorConfig()
	common.SetPerformanceMonitorConfig(cfg)
	t.Cleanup(func() { common.SetPerformanceMonitorConfig(previous) })
}

func TestSystemPerformanceCheckQueuesInsteadOf503(t *testing.T) {
	gin.SetMode(gin.TestMode)

	withAdmissionConfig(t, common.PerformanceMonitorConfig{
		Enabled:                true,
		CPUThreshold:           90,
		MemoryThreshold:        0,
		DiskThreshold:          0,
		CPUResumeThreshold:     80,
		AdmissionEnabled:       true,
		AdmissionMaxConcurrent: 1,
		AdmissionWaitingRoom:   8,
		AdmissionMaxPerUser:    0,
	})

	held, err := common.AcquireRelaySlot(context.Background(), 42)
	if err != nil {
		t.Fatalf("pre-acquire slot: %v", err)
	}
	defer held()

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Set("id", 42)

	done := make(chan struct{})
	go func() {
		SystemPerformanceCheck()(c)
		close(done)
	}()

	select {
	case <-done:
		t.Fatalf("middleware returned while the only slot was taken; status=%d body=%s", recorder.Code, recorder.Body.String())
	case <-time.After(120 * time.Millisecond):
	}

	if recorder.Code == http.StatusServiceUnavailable {
		t.Fatalf("CPU pressure must not be answered with 503, got body=%s", recorder.Body.String())
	}

	held()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("queued request was never admitted after the slot was released")
	}
}

func TestSystemPerformanceCheckBypassesWhenAdmissionDisabled(t *testing.T) {
	gin.SetMode(gin.TestMode)

	withAdmissionConfig(t, common.PerformanceMonitorConfig{
		Enabled:          true,
		CPUThreshold:     90,
		MemoryThreshold:  0,
		DiskThreshold:    0,
		AdmissionEnabled: false,
	})

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Set("id", 1)

	done := make(chan struct{})
	go func() {
		SystemPerformanceCheck()(c)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("admission disabled should not queue requests")
	}
}
