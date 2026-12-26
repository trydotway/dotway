package tools

import (
	"context"
	"testing"

	"dotway.dev/agent/internal/computer"
)

func TestUDRFeatureGatesDefaultToLegacyWithoutWorker(t *testing.T) {
	t.Setenv("DOTWAY_UDR_CAPTURE", "")
	t.Setenv("DOTWAY_UDR_INPUT", "")
	legacy := computer.New()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got, adapter, state := desktopBackendForSession(ctx, legacy)
	if adapter != nil || state.CaptureRequested || state.InputRequested ||
		state.CaptureActive || state.InputActive || state.Reason != "" {
		t.Fatalf("unexpected UDR default state: %#v adapter=%v", state, adapter)
	}
	if got == nil {
		t.Fatal("legacy backend was not preserved")
	}
}

func TestUDRInputGateCannotActivateWithoutObservationGate(t *testing.T) {
	t.Setenv("DOTWAY_UDR_CAPTURE", "")
	t.Setenv("DOTWAY_UDR_INPUT", "1")
	legacy := computer.New()
	ctx, cancel := context.WithCancel(context.Background())
	got, adapter, state := desktopBackendForSession(ctx, legacy)
	cancel()
	if got == nil || adapter == nil {
		t.Fatalf("legacy/adapter missing: got=%v adapter=%v", got, adapter)
	}
	if !state.InputRequested || state.InputActive || state.CaptureActive ||
		state.Reason != "UDR input requires the UDR observation gate" {
		t.Fatalf("unexpected independent gate state: %#v", state)
	}
}
