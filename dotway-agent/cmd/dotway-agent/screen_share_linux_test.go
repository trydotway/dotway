//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/ospermissions"
	platformservice "dotway.dev/agent/internal/service"
)

func TestScreenShareCommandShowsAndForgetsWithoutTheToken(t *testing.T) {
	config := t.TempDir()
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(config, "no-bus"))
	// Through the dotway command, as the person types it.
	run := func(args ...string) string {
		t.Helper()
		c, out := testCLI(t)
		if err := c.computerUse(append(append([]string{"screen"}, args...), "--state-dir", config)); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := run(); !strings.Contains(got, "No screen permission") {
		t.Fatal(got)
	}
	path := filepath.Join(config, "screen-share.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const token = "0f0e0d0c-0000-4000-8000-000000000001"
	raw := `{"schema":1,"scope":"one-monitor-pictures","device":"device-1","actor":"owner","uid":` + strconv.Itoa(os.Getuid()) + `,"computer_use":1,"since":"2026-12-31T06:00:00Z","used":"2026-12-31T06:10:00Z","token":"` + token + `"}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := run(); !strings.Contains(got, "device-1") || strings.Contains(got, token) {
		t.Fatal(got)
	}
	if got := run("forget"); !strings.Contains(got, "deleted") {
		t.Fatal(got)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("the file stayed")
	}
	if got := run("forget"); !strings.Contains(got, "Nothing was deleted") || !strings.Contains(got, config) {
		t.Fatal(got)
	}
	c, _ := testCLI(t)
	if err := c.computerUse([]string{"screen", "ask", "--state-dir", filepath.Join(config, "nobody")}); !errors.Is(err, ospermissions.ErrAgentSilent) {
		t.Fatalf("asked without an Agent: %v", err)
	}
	for _, args := range [][]string{{"screen", "allow"}, {"screen", "on"}, {"screen", "forget", "now"}} {
		if c.computerUse(args) == nil {
			t.Fatalf("%v was accepted", args)
		}
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("a command line gave the permission")
	}
}

// What the App gets, and every refusal of the Agent has words of its own.
func TestPermissionDocumentOnGNOME(t *testing.T) {
	dir := t.TempDir()
	desk := ospermissions.NewDesk(dir, ospermissions.SystemGNOME, "test")
	for name, tc := range map[string]struct {
		item      ospermissions.Item
		attention bool
	}{
		"granted":          {ospermissions.Item{Granted: true, Since: time.Now()}, false},
		"missing":          {ospermissions.Item{Last: "declined"}, true},
		"asking":           {ospermissions.Item{Pending: "badge"}, false},
		"Computer Use off": {ospermissions.Item{Blocked: "computer_use_off"}, false},
	} {
		tc.item.ID = computer.PermissionScreenRecording
		if err := desk.Publish(tc.item); err != nil {
			t.Fatal(err)
		}
		// The QA Agent runs in a terminal, not as a service.
		if view, ok := permissionDocument(dir, platformservice.Status{}); !ok || !view.Current || view.System != "gnome" || view.Attention != tc.attention {
			t.Errorf("%s: %+v", name, view)
		}
	}
	desk.Leave()
	if view, ok := permissionDocument(dir, platformservice.Status{}); !ok || view.Current {
		t.Error("the state of an Agent that ended counts as present")
	}
	for _, code := range []string{"already_granted", "computer_use_off", "owner_unknown", "locked", "busy", "unavailable"} {
		if screenAskRefusals[code] == "" {
			t.Errorf("no words for %q", code)
		}
	}
}

func TestInputShareCommand(t *testing.T) {
	config := t.TempDir()
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := inputShareCommand(append(args, "--state-dir", config), &out)
		return out.String(), err
	}
	if got, err := run(); err != nil || !strings.Contains(got, "No input permission") {
		t.Fatal(got, err)
	}
	record := `{"schema":1,"scope":"one-monitor-input","device":"device","actor":"own-1","uid":` + strconv.Itoa(os.Getuid()) + `,"since":"2026-12-31T00:00:00Z","used":"2026-12-31T00:00:00Z","token":"0f0e0d0c-0000-4000-8000-000000000001","devices":2}`
	path := filepath.Join(config, "input-share.json")
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := run()
	if err != nil || !strings.Contains(got, "chosen in GNOME: mouse.") || !strings.Contains(got, "Clipboard: no") || strings.Contains(got, "0f0e0d0c") {
		t.Fatal(got, err)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent")
	if got, err := run("forget"); err != nil || !strings.Contains(got, "is deleted") {
		t.Fatal(got, err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("still there")
	}
	if _, err := run("allow"); err == nil {
		t.Fatal("the command line gave a permission")
	}
}

func TestGNOMEInputIsOptionalAndForgetNeedsLiveAck(t *testing.T) {
	dir := t.TempDir()
	desk := ospermissions.NewDesk(dir, ospermissions.SystemGNOME, "test")
	defer desk.Leave()
	if err := desk.Publish(ospermissions.Item{ID: computer.PermissionScreenRecording, Granted: true}, ospermissions.Item{ID: computer.PermissionRemoteInput}); err != nil {
		t.Fatal(err)
	}
	if v, ok := permissionDocument(dir, platformservice.Status{}); !ok || !v.Current || v.Attention {
		t.Fatalf("unexpected permission warning: %+v", v)
	}
	if err := permissionsCommand([]string{"forget", "--state-dir", dir, "remote_input", "screen_recording"}); err == nil {
		t.Fatal("ambiguous forget accepted")
	}
	release, other := platformservice.HoldAgent(t.Context(), dir)
	defer release()
	if _, ok := platformservice.WorkingAgent(dir); other != nil || !ok {
		t.Fatal("test needs the profile lock")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := tellAgent(ctx, dir, computer.PermissionRemoteInput); !errors.Is(err, ospermissions.ErrAgentSilent) {
		t.Fatalf("reported success without confirmation: %v", err)
	}
	desk.Leave()
	if err := tellAgent(ctx, dir, computer.PermissionRemoteInput); !errors.Is(err, ospermissions.ErrAgentSilent) {
		t.Fatalf("stale heartbeat hid a running Agent: %v", err)
	}
}

func TestComputerUsePermissionHelp(t *testing.T) {
	c, out := testCLI(t)
	if err := c.computerUse([]string{"--help"}); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"screen", "input"} {
		if strings.Contains(out.String(), "dotway computer-use "+cmd) != (gnomePermissionHelp != "") {
			t.Fatal(out.String())
		}
	}
}
