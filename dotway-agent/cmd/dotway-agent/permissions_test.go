package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"dotway.dev/agent/internal/remote"
	platformservice "dotway.dev/agent/internal/service"
)

func TestReopenOnlyRestartsTheRegisteredAgent(t *testing.T) {
	dir := t.TempDir()
	own := "/Applications/Dotway.app/Contents/Helpers/Dotway Agent.app/Contents/MacOS/dotway-agent"
	registration := platformservice.Registration{Installed: true, BinaryPath: own, StateDir: dir}
	if !mayReopen(registration, own) {
		t.Error("the registered Agent stays without its new permission")
	}
	if mayReopen(platformservice.Registration{}, own) || mayReopen(registration, "/other/dotway-agent") {
		t.Error("started an Agent that nobody registered")
	}
	if err := remote.WriteConnectionIntent(dir, "stopped"); err != nil {
		t.Fatal(err)
	}
	if mayReopen(registration, own) {
		t.Error("started an Agent that the person switched off")
	}
}

func TestPermissionDocumentNeedsARunningAgent(t *testing.T) {
	dir := t.TempDir()
	if _, ok := permissionDocument(dir, platformservice.Status{Running: true}); ok {
		t.Fatal("a state without an Agent")
	}
	write := func(age time.Duration, screen string) {
		at := time.Now().Add(-age).UTC().Format(time.RFC3339Nano)
		raw := `{"schema":1,"updated_at":"` + at + `","guide":{},"items":[{"id":"screen_recording",` + screen + `},{"id":"accessibility","granted":true,"restart_required":false}]}`
		if err := os.WriteFile(filepath.Join(dir, "os-permissions.json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		age                         time.Duration
		screen                      string
		running, current, attention bool
	}{
		"fine":    {time.Second, `"granted":true,"restart_required":false`, true, true, false},
		"missing": {time.Second, `"granted":false,"restart_required":false`, true, true, true},
		"restart": {time.Second, `"granted":true,"restart_required":true`, true, true, true},
		"stopped": {time.Second, `"granted":true,"restart_required":false`, false, false, false},
		"old":     {time.Hour, `"granted":true,"restart_required":false`, true, false, false},
	} {
		write(tc.age, tc.screen)
		view, ok := permissionDocument(dir, platformservice.Status{Running: tc.running})
		if !ok || view.Current != tc.current || view.Attention != tc.attention {
			t.Errorf("%s: %+v %v", name, view, ok)
		}
	}
}

func TestPermissionStatusNeedsCurrentLaunchAgent(t *testing.T) {
	dir := t.TempDir()
	status := platformservice.Status{Manager: "launchd", Running: true, Detail: "state = running\n\tpid = 1234\n"}
	if permissionProcessMatches(status, 123) || permissionProcessMatches(status, 0) || !permissionProcessMatches(status, 1234) {
		t.Fatal("pid mismatch")
	}
	for _, tc := range []struct{ pid, fields, scope string }{
		{"1234", `"granted":true`, "all_apps"},
		{"1234", `"granted":true,"limited":true`, "chosen_apps"},
		{"1234", `"granted":true,"restart_required":true`, ""},
		{"1234", `"granted":false`, "none"},
		{"123", `"granted":true`, ""},
	} {
		at := time.Now().UTC().Format(time.RFC3339Nano)
		raw := `{"schema":1,"probe_pid":` + tc.pid + `,"updated_at":"` + at + `","items":[{"id":"screen_recording","granted":true},{"id":"accessibility",` + tc.fields + `}]}`
		if err := os.WriteFile(filepath.Join(dir, "os-permissions.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		view, ok := permissionDocument(dir, status)
		if !ok || string(view.InputScope) != tc.scope || view.Current != (tc.pid == "1234") {
			t.Fatalf("%+v got %+v", tc, view)
		}
	}
}
