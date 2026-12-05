package common

import (
	"context"
	"testing"
	"time"
)

func resetAdmissionGate(t *testing.T) {
	t.Helper()
	g := relayAdmissionGate
	g.mu.Lock()
	g.active = 0
	g.perUser = make(map[int]int)
	g.queue = nil
	g.cpuHigh = false
	g.lastCPU = 0
	g.wake = make(chan struct{})
	g.mu.Unlock()
	t.Cleanup(func() {
		g.mu.Lock()
		g.active = 0
		g.perUser = make(map[int]int)
		g.queue = nil
		g.cpuHigh = false
		g.wake = make(chan struct{})
		g.mu.Unlock()
		SetPerformanceMonitorConfig(PerformanceMonitorConfig{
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
	})
}

func admissionTestConfig() PerformanceMonitorConfig {
	return PerformanceMonitorConfig{
		Enabled:                true,
		CPUThreshold:           90,
		MemoryThreshold:        90,
		DiskThreshold:          90,
		CPUResumeThreshold:     80,
		AdmissionEnabled:       true,
		AdmissionMaxConcurrent: 1,
		AdmissionWaitingRoom:   16,
		AdmissionMaxPerUser:    0,
	}
}

func TestAdmissionWaitsInsteadOfRejecting(t *testing.T) {
	resetAdmissionGate(t)
	SetPerformanceMonitorConfig(admissionTestConfig())

	ctx := context.Background()
	first, err := AcquireRelaySlot(ctx, 1)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}

	type result struct {
		release func()
		err     error
	}
	done := make(chan result, 1)
	go func() {
		release, err := AcquireRelaySlot(ctx, 1)
		done <- result{release: release, err: err}
	}()

	select {
	case r := <-done:
		t.Fatalf("second request should have waited, got release=%v err=%v", r.release != nil, r.err)
	case <-time.After(80 * time.Millisecond):
	}

	if stats := GetAdmissionStats(); stats.Queued != 1 || stats.Active != 1 {
		t.Fatalf("unexpected stats while queued: %+v", stats)
	}

	first()

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("second acquire failed after release: %v", r.err)
		}
		r.release()
	case <-time.After(2 * time.Second):
		t.Fatal("second request was not admitted after a slot was released")
	}
}

func TestAdmissionPausesOnCPUAndResumesBelowHysteresis(t *testing.T) {
	resetAdmissionGate(t)
	SetPerformanceMonitorConfig(admissionTestConfig())

	ctx := context.Background()
	first, err := AcquireRelaySlot(ctx, 1)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}

	UpdateAdmissionCPU(95)
	if stats := GetAdmissionStats(); !stats.CPUHigh {
		t.Fatalf("gate should be in CPU-high state: %+v", stats)
	}

	done := make(chan error, 1)
	go func() {
		release, err := AcquireRelaySlot(ctx, 1)
		if err == nil {
			release()
		}
		done <- err
	}()

	select {
	case err := <-done:
		t.Fatalf("request must wait while CPU is high, got err=%v", err)
	case <-time.After(80 * time.Millisecond):
	}

	// Recovery sample alone cannot admit: the single slot is still held.
	UpdateAdmissionCPU(70)
	if stats := GetAdmissionStats(); stats.CPUHigh {
		t.Fatalf("gate should have resumed: %+v", stats)
	}
	select {
	case err := <-done:
		t.Fatalf("request admitted without a free slot, err=%v", err)
	case <-time.After(80 * time.Millisecond):
	}

	first()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("queued request failed after resume: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued request was not admitted after CPU recovered and a slot freed")
	}
}

func TestAdmissionPerUserCapIsFair(t *testing.T) {
	cfg := admissionTestConfig()
	cfg.AdmissionMaxConcurrent = 4
	cfg.AdmissionMaxPerUser = 1
	cfg.AdmissionWaitingRoom = 16
	resetAdmissionGate(t)
	SetPerformanceMonitorConfig(cfg)

	ctx := context.Background()
	userOne, err := AcquireRelaySlot(ctx, 1)
	if err != nil {
		t.Fatalf("user one first acquire: %v", err)
	}
	defer userOne()

	blocked := make(chan error, 1)
	go func() {
		release, err := AcquireRelaySlot(ctx, 1)
		if err == nil {
			release()
		}
		blocked <- err
	}()

	select {
	case err := <-blocked:
		t.Fatalf("second request from the same user must wait, err=%v", err)
	case <-time.After(80 * time.Millisecond):
	}

	// Another user still gets in: the noisy tenant does not own the gate.
	other, err := AcquireRelaySlot(ctx, 2)
	if err != nil {
		t.Fatalf("second user should be admitted immediately: %v", err)
	}
	other()

	userOne()
	select {
	case err := <-blocked:
		if err != nil {
			t.Fatalf("queued same-user request failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued same-user request was not admitted after release")
	}
}

func TestAdmissionCancelRemovesWaiter(t *testing.T) {
	resetAdmissionGate(t)
	SetPerformanceMonitorConfig(admissionTestConfig())

	first, err := AcquireRelaySlot(context.Background(), 1)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := AcquireRelaySlot(ctx, 1)
		done <- err
	}()

	time.Sleep(50 * time.Millisecond)
	if stats := GetAdmissionStats(); stats.Queued != 1 {
		t.Fatalf("expected one waiter, got %+v", stats)
	}

	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled waiter must return an error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled waiter was not released")
	}

	if stats := GetAdmissionStats(); stats.Queued != 0 || stats.Active != 1 {
		t.Fatalf("waiter should be gone and slot still held: %+v", stats)
	}
	first()
}
