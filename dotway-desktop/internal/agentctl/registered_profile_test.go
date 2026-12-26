package agentctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

func registrationHelper(args []string) int {
	if !reflect.DeepEqual(args, []string{"service", "config"}) {
		return 98
	}
	if os.Getenv("DOTWAY_PROFILE_PROBE_SLEEP") == "1" {
		time.Sleep(time.Minute)
	}
	if os.Getenv("DOTWAY_PROFILE_PROBE_FAIL") == "1" {
		return 3
	}
	fmt.Fprintln(os.Stdout, os.Getenv("DOTWAY_PROFILE_FIXTURE"))
	return 0
}

func profileFixture(t *testing.T) (Config, map[string]any) {
	t.Helper()
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skip("registered-profile discovery targets Windows and Linux")
	}
	agent, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOTWAY_AGENTCTL_HELPER", "1")
	t.Setenv("DOTWAY_AGENTCTL_HELPER_MODE", "registered-profile")
	t.Setenv("DOTWAY_PROFILE_PROBE_SLEEP", "")
	t.Setenv("DOTWAY_PROFILE_PROBE_FAIL", "")
	return Config{AgentPath: agent}, map[string]any{"schema": 1, "installed": true, "binary_path": agent, "state_dir": filepath.Join(t.TempDir(), "uat-agent"), "server_url": "https://mcp-uat.example.test"}
}

func setProfileFixture(t *testing.T, value map[string]any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOTWAY_PROFILE_FIXTURE", string(raw))
}

func TestDefaultDesktopUsesRegisteredProfileWithoutCreatingState(t *testing.T) {
	cfg, fixture := profileFixture(t)
	setProfileFixture(t, fixture)
	got, err := ResolveRegisteredProfile(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.StateDir != fixture["state_dir"] || got.ServerURL != fixture["server_url"] || got.AgentPath != cfg.AgentPath {
		t.Fatalf("wrong selected profile: %#v", got)
	}
	if _, err := os.Stat(got.StateDir); !os.IsNotExist(err) {
		t.Fatalf("discovery touched profile state: %v", err)
	}
	// A retained origin still works after logout removed pairing; discovery
	// has no dependency on pairing or private identity.
	controller, err := New(got)
	if err != nil {
		t.Fatal(err)
	}
	if controller.cfg.ServerURL != fixture["server_url"] {
		t.Fatalf("origin without pairing = %q", controller.cfg.ServerURL)
	}
}

func TestRegisteredProfileExplicitFlagsWin(t *testing.T) {
	cfg, fixture := profileFixture(t)
	setProfileFixture(t, fixture)
	cfg.ServerURL = "https://explicit.example.test"
	got, err := ResolveRegisteredProfile(t.Context(), cfg)
	if err != nil || got.ServerURL != cfg.ServerURL || got.StateDir != fixture["state_dir"] {
		t.Fatalf("explicit server not preserved: %#v, %v", got, err)
	}
	cfg.StateDir = filepath.Join(t.TempDir(), "explicit-profile")
	t.Setenv("DOTWAY_PROFILE_PROBE_FAIL", "1")
	got, err = ResolveRegisteredProfile(t.Context(), cfg)
	if err != nil || !reflect.DeepEqual(got, cfg) {
		t.Fatalf("explicit profile triggered discovery: %#v, %v", got, err)
	}
}

func TestFreshDesktopDoesNotGuessLegacyProfile(t *testing.T) {
	cfg, _ := profileFixture(t)
	setProfileFixture(t, map[string]any{"schema": 1, "installed": false})
	got, err := ResolveRegisteredProfile(t.Context(), cfg)
	if err != nil || !reflect.DeepEqual(got, cfg) {
		t.Fatalf("fresh profile was redirected: %#v, %v", got, err)
	}
}

func TestRegisteredProfileRejectsInvalidMetadata(t *testing.T) {
	for _, name := range []string{"missing-schema", "missing-installed", "relative-state", "userinfo", "origin-path", "origin-query", "uninstalled-with-data"} {
		t.Run(name, func(t *testing.T) {
			cfg, fixture := profileFixture(t)
			switch name {
			case "missing-schema":
				delete(fixture, "schema")
			case "missing-installed":
				delete(fixture, "installed")
			case "relative-state":
				fixture["state_dir"] = "relative"
			case "userinfo":
				fixture["server_url"] = "https://user:secret@example.test"
			case "origin-path":
				fixture["server_url"] = "https://example.test/another-service"
			case "origin-query":
				fixture["server_url"] = "https://example.test?token=hidden"
			case "uninstalled-with-data":
				fixture["installed"] = false
			}
			setProfileFixture(t, fixture)
			if _, err := ResolveRegisteredProfile(t.Context(), cfg); err == nil {
				t.Fatal("invalid registration silently selected a default profile")
			}
		})
	}
}

func TestRegisteredProfileFailureAndCancellationDoNotFallBack(t *testing.T) {
	cfg, fixture := profileFixture(t)
	setProfileFixture(t, fixture)
	t.Setenv("DOTWAY_PROFILE_PROBE_FAIL", "1")
	if _, err := ResolveRegisteredProfile(t.Context(), cfg); err == nil {
		t.Fatal("failed probe silently fell back")
	}
	t.Setenv("DOTWAY_PROFILE_PROBE_FAIL", "")
	t.Setenv("DOTWAY_PROFILE_PROBE_SLEEP", "1")
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	if _, err := ResolveRegisteredProfile(ctx, cfg); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("context error lost: %v", err)
	}
}

// Spec 013: there is one Agent per user. The App follows the registration
// whichever program it names, and asks the core it brings for every change.
func TestDesktopFollowsEveryRegistration(t *testing.T) {
	cfg, fixture := profileFixture(t)
	for _, dir := range []string{filepath.Join(t.TempDir(), ".dotway", "runtime", "2.0.0-0123456789ab"), filepath.Join(t.TempDir(), "Dotway")} {
		fixture["binary_path"] = filepath.Join(dir, "dotway-agent")
		setProfileFixture(t, fixture)
		got, err := ResolveRegisteredProfile(t.Context(), cfg)
		if err != nil || got.AgentPath != cfg.AgentPath || got.StateDir != fixture["state_dir"] || got.ServerURL != fixture["server_url"] {
			t.Fatalf("%s: %#v %v", dir, got, err)
		}
	}
}
