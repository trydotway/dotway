package agentctl

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
	case "enroll":
		return 0
	case "service":
		if len(args) > 1 && (args[1] == "install" || args[1] == "start") {
			return 0
		}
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

func TestControllerGatewayArguments(t *testing.T) {
	cases := []struct {
		name          string
		explicit      string
		gateway       string
		wantServer    string
		statusFailure bool
	}{
		{"inherit-paired-uat", "", "https://mcp-uat.trydotway.com", "https://mcp-uat.trydotway.com", false},
		{"explicit-override", "https://override.example.test", "https://mcp-uat.trydotway.com", "https://override.example.test", false},
		{"fresh-profile-default", "", "", "", false},
		{"status-failure-stops-action", "", "https://mcp-uat.trydotway.com", "", true},
	}
	for _, action := range []string{"enroll", "repair"} {
		t.Run(action, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					controller, logPath := gatewayControllerFixture(t, tc.explicit, tc.gateway, tc.statusFailure)
					var err error
					if action == "enroll" {
						err = controller.Enroll(t.Context(), nil)
					} else {
						err = controller.RepairBackground(t.Context())
					}
					if tc.statusFailure != (err != nil) {
						t.Errorf("action error=%v; expect status-failure=%v", err, tc.statusFailure)
					}
					calls := readGatewayArgs(t, logPath)
					if tc.statusFailure {
						if len(calls) != 1 || calls[0][0] != "status" {
							t.Errorf("failed origin resolution performed an action: %v", calls)
						}
					} else {
						mutation := []string{"enroll", "--state-dir", controller.cfg.StateDir}
						if action == "repair" {
							mutation = []string{"service", "install", "--state-dir", controller.cfg.StateDir}
						}
						if tc.wantServer != "" {
							mutation = append(mutation, "--server", tc.wantServer)
						}
						if action == "enroll" {
							mutation = append(mutation, "--approval-timeout", "10m")
						}
						expected := [][]string{}
						if tc.explicit == "" {
							expected = append(expected, []string{"status", "--state-dir", controller.cfg.StateDir})
						}
						expected = append(expected, mutation)
						if action == "repair" {
							expected = append(expected,
								[]string{"status", "--state-dir", controller.cfg.StateDir},
								[]string{"service", "start", "--state-dir", controller.cfg.StateDir},
							)
						}
						if !reflect.DeepEqual(calls, expected) {
							t.Errorf("argv=%v; want %v", calls, expected)
						}
					}
					if controller.cfg.ServerURL != tc.explicit {
						t.Error("resolving profile origin mutated shared Config.ServerURL")
					}
					for _, name := range []string{"pairing.json", "identity.json"} {
						content, err := os.ReadFile(filepath.Join(controller.cfg.StateDir, name))
						if err != nil || string(content) != "fixture-"+name {
							t.Errorf("gateway resolution changed %s: %v", name, err)
						}
					}
				})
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

func TestControllerGatewayProbeIsBounded(t *testing.T) {
	controller, logPath := gatewayControllerFixture(t, "", "https://mcp-uat.trydotway.com", false)
	t.Setenv("DOTWAY_AGENTCTL_STATUS_SLEEP", "1")
	started := time.Now()
	if err := controller.Enroll(t.Context(), nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("gateway status probe did not preserve its deadline: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 6*time.Second {
		t.Fatalf("gateway probe inherited enrollment timeout: %v", elapsed)
	}
	calls := readGatewayArgs(t, logPath)
	if len(calls) != 1 || calls[0][0] != "status" {
		t.Fatalf("gateway timeout started enrollment: %v", calls)
	}
}
