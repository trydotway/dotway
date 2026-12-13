//go:build linux

package service

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestSystemdUnitIsNativeBrandedAndRestartable(t *testing.T) {
	config := Config{
		BinaryPath: "/opt/dotway/bin/dotway-agent",
		StateDir:   "/home/test/.config/dotway/agent",
		ServerURL:  "https://mcp.dotway.example",
	}
	if err := config.Validate(); err != nil {
		t.Fatal(err)
	}
	unit := string(renderSystemd(config))
	for _, required := range []string{
		"Description=Dotway Agent",
		"ExecStart=\"/opt/dotway/bin/dotway-agent\" \"service-run\"",
		"Restart=on-failure",
		"RestartPreventExitStatus=78",
		"StartLimitIntervalSec=60",
		"StartLimitBurst=5",
	} {
		if !strings.Contains(unit, required) {
			t.Fatalf("unit missing %q: %s", required, unit)
		}
	}
	for _, legacy := range []string{"DOTB MCP", "dotb-mcp-agent", "node ", "npm ", "electron"} {
		if strings.Contains(strings.ToLower(unit), strings.ToLower(legacy)) {
			t.Fatalf("legacy/runtime dependency leaked into service unit: %q", legacy)
		}
	}
}

func TestServiceConfigRejectsRelativePaths(t *testing.T) {
	if err := (Config{BinaryPath: "dotway-agent", StateDir: "state", ServerURL: "https://example.test"}).Validate(); err == nil {
		t.Fatal("relative service paths accepted")
	}
}

func TestRunManagedCancelsOnLinuxServiceSignals(t *testing.T) {
	var cancel context.CancelFunc
	var gotSignals []os.Signal
	stopCalled := false
	notify := func(parent context.Context, signals ...os.Signal) (context.Context, context.CancelFunc) {
		gotSignals = append(gotSignals, signals...)
		ctx, cancelContext := context.WithCancel(parent)
		cancel = cancelContext
		return ctx, func() {
			stopCalled = true
			cancelContext()
		}
	}
	err := runManagedWithNotify(func(ctx context.Context) error {
		cancel()
		<-ctx.Done()
		return ctx.Err()
	}, notify)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("managed run returned %v, want context canceled", err)
	}
	if !stopCalled {
		t.Fatal("signal notification was not stopped")
	}
	if len(gotSignals) != 2 || gotSignals[0] != os.Interrupt || gotSignals[1] != syscall.SIGTERM {
		t.Fatalf("managed signals = %v, want interrupt + SIGTERM", gotSignals)
	}
}
