package tools

import (
	"context"
	"errors"
	"testing"

	"dotway.dev/agent/internal/engine"
)

func TestAgentShutdownReturnsReceiptAndDeferredDisconnect(t *testing.T) {
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	if err := RegisterAgentLifecycle(registry, func(context.Context) error {
		calls++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	result, err := registry.Call(context.Background(), "shutdown", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("disconnect callback calls=%d, want 1", calls)
	}
	out, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("shutdown result type=%T", result)
	}
	if action := engine.TakePostResponseAction(out); action != engine.PostResponseDisconnectSession {
		t.Fatalf("post-response action=%q, want disconnect", action)
	}
	structured, _ := out["structuredContent"].(map[string]any)
	if structured["status"] != "disconnecting" || structured["operating_system_shutdown"] != false ||
		structured["enrollment_preserved"] != true || structured["device_identity_preserved"] != true {
		t.Fatalf("shutdown receipt=%+v", structured)
	}
}

func TestAgentShutdownFailureDoesNotScheduleDisconnect(t *testing.T) {
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	want := errors.New("intent write failed")
	if err := RegisterAgentLifecycle(registry, func(context.Context) error { return want }); err != nil {
		t.Fatal(err)
	}
	result, err := registry.Call(context.Background(), "shutdown", map[string]any{})
	if !errors.Is(err, want) {
		t.Fatalf("shutdown error=%v, want %v", err, want)
	}
	if result != nil {
		t.Fatalf("failed shutdown returned result: %+v", result)
	}
}

func TestAgentLifecycleRequiresCallback(t *testing.T) {
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err = RegisterAgentLifecycle(registry, nil); err == nil {
		t.Fatal("nil lifecycle callback was accepted")
	}
}
