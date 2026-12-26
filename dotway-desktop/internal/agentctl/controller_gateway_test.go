package agentctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// gatewayArgsHelper is a subprocess-only CLI fixture. It records argv and emits
// local status without reading real pairing, opening a browser or installing.
func gatewayArgsHelper(args []string) int {
	logFile, err := os.OpenFile(os.Getenv("DOTWAY_AGENTCTL_ARGS_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 97
	}
	err = json.NewEncoder(logFile).Encode(args)
	closeErr := logFile.Close()
	if err != nil || closeErr != nil || len(args) == 0 {
		return 98
	}
	switch args[0] {
	case "status":
		if os.Getenv("DOTWAY_AGENTCTL_STATUS_SLEEP") == "1" {
			time.Sleep(time.Minute)
		}
		if os.Getenv("DOTWAY_AGENTCTL_STATUS_ERROR") == "1" {
			return 3
		}
		status := map[string]any{
			"enrolled": true,
			"gateway":  os.Getenv("DOTWAY_AGENTCTL_GATEWAY"),
			"service":  map[string]any{"manager": "windows-user-startup", "installed": true, "enabled": true, "running": false},
		}
		if json.NewEncoder(os.Stdout).Encode(status) != nil {
			return 96
		}
		return 0
	case "up", "down":
		for _, line := range strings.Split(os.Getenv("DOTWAY_AGENTCTL_EVENTS"), "\n") {
			if delay, ok := strings.CutPrefix(line, "sleep "); ok {
				wait, _ := time.ParseDuration(delay)
				time.Sleep(wait)
				continue
			}
			fmt.Println(line)
		}
		if strings.Contains(os.Getenv("DOTWAY_AGENTCTL_EVENTS"), `"ok":true`) {
			return 0
		}
		return 1
	}
	return 99
}

func gatewayControllerFixture(t *testing.T, explicit, gateway string, statusFailure bool) (*Controller, string) {
	t.Helper()
	t.Setenv("DOTWAY_AGENTCTL_HELPER", "1")
	t.Setenv("DOTWAY_AGENTCTL_HELPER_MODE", "gateway-args")
	t.Setenv("DOTWAY_AGENTCTL_GATEWAY", gateway)
	t.Setenv("DOTWAY_AGENTCTL_STATUS_ERROR", "")
	t.Setenv("DOTWAY_AGENTCTL_STATUS_SLEEP", "")
	if statusFailure {
		t.Setenv("DOTWAY_AGENTCTL_STATUS_ERROR", "1")
	}
	logPath := filepath.Join(t.TempDir(), "argv.jsonl")
	t.Setenv("DOTWAY_AGENTCTL_ARGS_LOG", logPath)
	agent, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(t.TempDir(), "isolated profile")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A resolution probe must never rewrite pairing or migrate identities.
	for _, name := range []string{"pairing.json", "identity.json"} {
		if err := os.WriteFile(filepath.Join(stateDir, name), []byte("fixture-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	controller, err := New(Config{AgentPath: agent, StateDir: stateDir, ServerURL: explicit})
	if err != nil {
		t.Fatal(err)
	}
	return controller, logPath
}

func readGatewayArgs(t *testing.T, path string) [][]string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	var calls [][]string
	for decoder.More() {
		var args []string
		if err := decoder.Decode(&args); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, args)
	}
	return calls
}

func TestCoreCommands(t *testing.T) {
	inPlace := InPlace
	t.Cleanup(func() { InPlace = inPlace })
	for _, explicit := range []string{"", "https://override.example.test"} {
		for _, place := range []bool{false, true} {
			InPlace = place
			controller, logPath := gatewayControllerFixture(t, explicit, "https://mcp-uat.trydotway.com", false)
			t.Setenv("DOTWAY_AGENTCTL_EVENTS", strings.Join([]string{
				`{"event":"step","id":"sign_in","state":"running"}`,
				`{"event":"verification","code":"JA3J-U2UZ","url":"https://trydotway.com/portal/verify"}`,
				`{"event":"something-new","id":7}`, `not json`,
				`{"event":"step","id":"sign_in","state":"done"}`,
				`{"event":"result","ok":true,"state":"connected"}`,
			}, "\n"))
			var waiting []bool
			signedIn, err := controller.Up(t.Context(), func(on bool) { waiting = append(waiting, on) })
			if err != nil || !signedIn || !reflect.DeepEqual(waiting, []bool{true, false}) {
				t.Fatalf("signedIn=%v waiting=%v err=%v", signedIn, waiting, err)
			}
			if err = controller.Down(t.Context()); err != nil {
				t.Fatal(err)
			}
			profile := []string{"--state-dir", controller.cfg.StateDir}
			if explicit != "" {
				profile = append(profile, "--server", explicit)
			}
			owner := "--take-over"
			if place {
				owner = "--in-place"
			}
			want := [][]string{
				append([]string{"up", "--json", "--open", "--yes", owner}, profile...),
				append([]string{"down", "--json"}, profile...),
			}
			if calls := readGatewayArgs(t, logPath); !reflect.DeepEqual(calls, want) {
				t.Errorf("argv=%v; want %v", calls, want)
			}
			for _, name := range []string{"pairing.json", "identity.json"} {
				content, err := os.ReadFile(filepath.Join(controller.cfg.StateDir, name))
				if err != nil || string(content) != "fixture-"+name {
					t.Errorf("the App changed %s: %v", name, err)
				}
			}
		}
	}
}

func TestCoreFailuresKeepTheirCode(t *testing.T) {
	for code, want := range map[string]string{
		"sign_in_timeout": "The approval was not given in time. Turn the switch on to try again.",
		"connect_timeout": "Dotway runs but cannot reach the Gateway. Check the network.",
		"busy":            "Another Dotway command is still running. Try again in a moment.",
		"plan_limit":      pausedDetail,
		"some_new_code":   "Agent action failed. Check Diagnostics or OS permissions.",
	} {
		controller, _ := gatewayControllerFixture(t, "", "", false)
		t.Setenv("DOTWAY_AGENTCTL_EVENTS", `{"event":"result","ok":false,"code":"`+code+`","message":"token=secret"}`)
		_, err := controller.Up(t.Context(), nil)
		var core *CoreError
		if !errors.As(err, &core) || core.Code != code || ActionErrorMessage(err) != want || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v %q", code, err, ActionErrorMessage(err))
		}
	}
	controller, _ := gatewayControllerFixture(t, "", "", false)
	t.Setenv("DOTWAY_AGENTCTL_EVENTS", "nothing useful")
	if err := controller.Down(t.Context()); err == nil {
		t.Error("a core without a result passed for a success")
	}
}

// Switching off while the core waits for an approval ends at once; while it
// replaces the Agent, that step is finished first.
func TestCoreStopRequest(t *testing.T) {
	for name, tc := range map[string]struct {
		events   string
		min, max time.Duration
	}{
		"approval":  {`{"event":"step","id":"sign_in","state":"running"}` + "\nsleep 20s", 0, 3 * time.Second},
		"replacing": {`{"event":"step","id":"stop","state":"running"}` + "\nsleep 900ms\n" + `{"event":"step","id":"start","state":"done"}` + "\nsleep 20s", 700 * time.Millisecond, 5 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			controller, _ := gatewayControllerFixture(t, "", "", false)
			t.Setenv("DOTWAY_AGENTCTL_EVENTS", tc.events)
			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer cancel()
			started := time.Now()
			_, err := controller.Up(ctx, nil)
			if took := time.Since(started); !errors.Is(err, context.DeadlineExceeded) || took < tc.min || took > tc.max {
				t.Fatalf("after %s: %v", took, err)
			}
		})
	}
}

func TestControllerCommandPreservesContextError(t *testing.T) {
	controller, _ := gatewayControllerFixture(t, "", "", false)
	t.Setenv("DOTWAY_AGENTCTL_STATUS_SLEEP", "1")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := controller.Status(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("status timeout lost context error: %v", err)
	}
	canceled, stop := context.WithCancel(t.Context())
	stop()
	if _, err := controller.Status(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("status cancellation lost context error: %v", err)
	}
}
