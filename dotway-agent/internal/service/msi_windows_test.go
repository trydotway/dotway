package service

import (
	"fmt"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

func msiFixture() (msiPaths, msiValues) {
	paths := msiPaths{"C:\\Program Files\\Dotway", "C:\\Users\\Sample User\\AppData\\Local\\Programs", "C:\\Users\\Sample User\\AppData\\Roaming\\Dotway"}
	state := filepath.Join(paths.roaming, "ProdAgent")
	cfg := Config{filepath.Join(paths.programs, "dotway", "dotway-agent.exe"), state, prodOrigin}
	desktop := windows.ComposeCommandLine([]string{filepath.Join(paths.programs, "Dotway", "dotway.exe"), "--autostart", "--state-dir", state, "--server", prodOrigin, "--portal", "https://trydotway.com"})
	return paths, msiValues{cfg.BinaryPath, state, prodOrigin, composeServiceBinaryPath(cfg, syscall.EscapeArg), desktop, windows.ComposeCommandLine([]string{filepath.Join(paths.programs, "dotway-prod", "dotway-tray.exe")})}
}

func TestMSIPlan(t *testing.T) {
	paths, v := msiFixture()
	want := filepath.Join(paths.machine, "dotway-agent.exe")
	for _, tc := range []struct {
		name   string
		change func(*msiValues)
		reject bool
	}{
		{"preserve profile", func(*msiValues) {}, false},
		{"agent disabled", func(a *msiValues) { a.agent = "" }, false},
		{"desktop disabled", func(a *msiValues) { a.desktop = "" }, false},
		{"prior launcher", func(a *msiValues) { a.binary = filepath.Join(paths.programs, "dotway-prod", "dotway-agent.exe") }, false},
		{"partial migration", func(a *msiValues) { a.binary = want }, false},
		{"unexpected server", func(a *msiValues) { a.server = "https://example.test" }, true},
		{"state changed", func(a *msiValues) { a.state = filepath.Join(paths.roaming, "Other") }, true},
		{"unexpected arguments", func(a *msiValues) { a.agent += " --other" }, true},
		{"agent override", func(a *msiValues) { a.desktop += " --agent C:\\other.exe" }, true},
		{"relative profile", func(a *msiValues) { a.state = "..\\Agent" }, true},
		{"malformed run", func(a *msiValues) { a.agent = "other.exe" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := v
			tc.change(&before)
			next, err := paths.plan(before)
			if tc.reject {
				if err == nil || next != before {
					t.Fatal("unsafe input accepted")
				}
				return
			}
			if err != nil || next.state != before.state || next.server != before.server || next.binary != want || next.tray != "" {
				t.Fatalf("bad plan: %+v %v", next, err)
			}
			for i, pair := range [][2]string{{before.agent, next.agent}, {before.desktop, next.desktop}} {
				if pair[0] == "" {
					if pair[1] != "" {
						t.Fatal("enabled missing entry")
					}
					continue
				}
				old, _ := windows.DecomposeCommandLine(pair[0])
				got, _ := windows.DecomposeCommandLine(pair[1])
				if len(got) < 1 || !reflect.DeepEqual(old[1:], got[1:]) || got[0] != []string{want, filepath.Join(paths.machine, "dotway.exe")}[i] {
					t.Fatal("profile arguments changed")
				}
			}
			again, err := paths.plan(next)
			if err != nil || again != next {
				t.Fatal("repair is not idempotent")
			}
		})
	}
	for _, old := range []msiValues{{}, {binary: "D:\\Independent\\dotway-agent.exe"}, {desktop: "custom.exe", tray: "other.exe"}} {
		if got, err := paths.plan(old); got != old || err != nil {
			t.Fatal("unrelated registration changed")
		}
	}
}
func TestMSIPlanMovesTheAgentPathOfEarlyBuilds(t *testing.T) {
	paths, old := msiFixture()
	want := filepath.Join(paths.machine, "dotway-agent.exe")
	desktop := old.desktop
	for _, agent := range []string{filepath.Join(paths.programs, "dotway-prod", "dotway-agent.exe"), want} {
		old.desktop = desktop + " --agent " + windows.EscapeArg(agent)
		next, err := paths.plan(old)
		if err != nil {
			t.Fatal(agent, err)
		}
		args, err := windows.DecomposeCommandLine(next.desktop)
		if err != nil || args[0] != filepath.Join(paths.machine, "dotway.exe") || args[len(args)-2] != "--agent" || args[len(args)-1] != want {
			t.Fatal(args, err)
		}
		if again, err := paths.plan(next); err != nil || again != next {
			t.Fatal("repair is not idempotent", err)
		}
	}
}

func TestMSIRegistryRollback(t *testing.T) {
	p, old := msiFixture()
	next, err := p.plan(old)
	if err != nil {
		t.Fatal(err)
	}
	// Never use the real Run or Agent key in this test.
	path := fmt.Sprintf("Software\\DotwayMSITest-%d", os.Getpid())
	k, existed, err := registry.CreateKey(registry.CURRENT_USER, path, registry.ALL_ACCESS)
	if err != nil || existed {
		t.Fatal("expected a new isolated fixture key")
	}
	defer registry.DeleteKey(registry.CURRENT_USER, path)
	defer k.Close()
	for name, v := range map[string]string{"StateDir": old.state, "ServerURL": old.server, "BinaryPath": old.binary, "dotway": old.desktop, "Dotway Tray": old.tray, windowsRunValueName: old.agent, "IdentityCanary": "unchanged"} {
		if err := k.SetStringValue(name, v); err != nil {
			t.Fatal(err)
		}
	}
	edits := msiEdits(k, k, old, next)
	broken := append([]msiEdit(nil), edits...)
	broken[len(broken)-1].before = "concurrent change"
	if err := msiApply(broken); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("expected collision, got %v", err)
	}
	if got, err := msiRead(k, k); err != nil || got != old {
		t.Fatal("rollback did not restore the original entries")
	}
	if err := msiApply(edits); err != nil {
		t.Fatal(err)
	}
	if got, err := msiRead(k, k); err != nil || got != next {
		t.Fatal("registration diverged")
	}
	if v, err := msiString(k, "IdentityCanary"); err != nil || v != "unchanged" {
		t.Fatal("touched unrelated data")
	}
}
