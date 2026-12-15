package agentctl

import (
	"encoding/json"
	"os"
	"testing"
)

// The live test runner has exactly the same image path as the status helper.
// On Windows this reproduces a status/diagnostics CLI being mistaken for the
// background Agent, without starting a real Agent or changing registration.
func probeReadinessFixture(t *testing.T, fixture Status) Status {
	t.Helper()
	t.Setenv("DOTWAY_AGENTCTL_HELPER", "1")
	t.Setenv("DOTWAY_AGENTCTL_HELPER_MODE", "status-fixture")
	raw, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOTWAY_AGENTCTL_STATUS_FIXTURE", string(raw))
	agent, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	controller, err := New(Config{AgentPath: agent, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	status, err := controller.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func TestControllerStatusIgnoresUnownedSameImageProcess(t *testing.T) {
	cases := []struct {
		name         string
		manager      string
		installed    bool
		running      bool
		lifecycle    string
		presentation string
		connected    bool
	}{
		{"stale-ready-managed-stopped", "windows-user-startup", true, false, "ready", "Offline", false},
		{"ready-managed-running", "windows-user-startup", true, true, "ready", "Connected", true},
		{"reconnecting-managed-stopped", "windows-user-startup", true, false, "reconnecting", "Offline", false},
		{"reconnecting-managed-running", "windows-user-startup", true, true, "reconnecting", "Reconnecting", false},
		{"stale-ready-unregistered", "windows-user-startup", false, false, "ready", "Offline", false},
		{"stale-ready-legacy-manager", "windows-service", true, false, "ready", "Offline", false},
		{"stale-ready-without-manager", "", false, false, "ready", "Offline", false},
		{"auth-required-running", "windows-user-startup", true, true, "auth_required", "Sign in required", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wanted := true
			fixture := Status{
				Enrolled: true, ConnectionWanted: &wanted,
				Lifecycle: Lifecycle{State: tc.lifecycle},
				Service: ServiceStatus{
					Manager: tc.manager, Installed: tc.installed,
					Enabled: tc.installed, Running: tc.running,
				},
			}
			status := probeReadinessFixture(t, fixture)
			if status.AgentRunning != tc.running {
				t.Fatalf("same-image process changed managed readiness: AgentRunning=%v service.Running=%v", status.AgentRunning, tc.running)
			}
			if got := status.Connected(); got != tc.connected {
				t.Errorf("Connected()=%v want %v", got, tc.connected)
			}
			if got, _ := status.Presentation(); got != tc.presentation {
				t.Errorf("Presentation()=%q want %q", got, tc.presentation)
			}
			if !status.Enrolled || status.ConnectionWanted == nil || !*status.ConnectionWanted {
				t.Error("readiness probing changed enrollment or durable connection intent")
			}
		})
	}
}

func TestConnectionStartsAfterStaleReadyProcessProbe(t *testing.T) {
	wanted := true
	status := probeReadinessFixture(t, Status{
		Enrolled: true, ConnectionWanted: &wanted,
		Lifecycle: Lifecycle{State: "ready"},
		Service:   ServiceStatus{Manager: "windows-user-startup", Installed: true, Enabled: true},
	})
	backend := connectionFixture(true, true, false)
	backend.status = status
	manager := NewConnectionManager(backend, nil, nil)
	manager.Request(true)
	waitSettled(t, manager)
	checkConnection(t, backend, true)
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.counts["start"] != 1 || backend.counts["install"] != 0 || backend.counts["enroll"] != 0 {
		t.Fatalf("stale readiness prevented a single start of the enrolled Agent: %v", backend.counts)
	}
}
