package agentctl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("DOTWAY_AGENTCTL_HELPER") == "1" {
		mode := os.Getenv("DOTWAY_AGENTCTL_HELPER_MODE")
		args := os.Args[1:]
		if mode == "gateway-args" {
			os.Exit(gatewayArgsHelper(args))
		}
		if mode == "registered-profile" {
			os.Exit(registrationHelper(args))
		}
		if len(args) > 0 && args[0] == "status" {
			switch mode {
			case "status-fixture":
				fmt.Fprintln(os.Stdout, os.Getenv("DOTWAY_AGENTCTL_STATUS_FIXTURE"))
				os.Exit(0)
			case "stderr-failure":
				fmt.Fprintln(os.Stderr, "secret-token-should-not-surface")
				os.Exit(1)
			case "missing-windows-service":
				fmt.Fprintln(os.Stdout, `{"enrolled":true,"service":{"manager":"windows-service","installed":false}}`)
				os.Exit(0)
			}
		}
		os.Exit(99)
	}
	os.Exit(m.Run())
}

func TestStatusPresentation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   Status
		want string
	}{
		{"not-enrolled", Status{}, "Not enrolled"},
		{"logged-out", Status{Lifecycle: Lifecycle{State: "logged_out"}}, "Stopped"},
		{"ready-service", Status{Enrolled: true, Lifecycle: Lifecycle{State: "ready"}, Service: ServiceStatus{Running: true}}, "Connected"},
		{"ready-stale-agent-stopped", Status{Enrolled: true, Lifecycle: Lifecycle{State: "ready", UpdatedAt: time.Unix(1, 0)}}, "Offline"},
		{"ready-user-run-old-lifecycle-still-live", Status{Enrolled: true, AgentRunning: true, Lifecycle: Lifecycle{State: "ready", UpdatedAt: time.Unix(1, 0)}}, "Connected"},
		{"reconnecting-running", Status{Enrolled: true, AgentRunning: true, Lifecycle: Lifecycle{State: "reconnecting"}}, "Reconnecting"},
		{"reconnecting-agent-stopped", Status{Enrolled: true, Lifecycle: Lifecycle{State: "reconnecting"}}, "Offline"},
		{"offline-running", Status{Enrolled: true, AgentRunning: true, Lifecycle: Lifecycle{State: "offline"}}, "Connecting"},
		{"offline-stopped", Status{Enrolled: true, Lifecycle: Lifecycle{State: "offline"}}, "Offline"},
		{"stopped", Status{Enrolled: true, Lifecycle: Lifecycle{State: "stopped"}}, "Stopped"},
		{"auth-required", Status{Enrolled: true, Lifecycle: Lifecycle{State: "auth_required"}}, "Sign in required"},
		{"not-enrolled-record", Status{Enrolled: true, Lifecycle: Lifecycle{State: "not_enrolled"}}, "Sign in required"},
		{"revoked", Status{Enrolled: true, Lifecycle: Lifecycle{State: "revoked"}}, "Revoked"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, _ := tc.in.Presentation()
			if got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

func TestControllerStatusDoesNotExposeStderr(t *testing.T) {
	t.Setenv("DOTWAY_AGENTCTL_HELPER", "1")
	t.Setenv("DOTWAY_AGENTCTL_HELPER_MODE", "stderr-failure")
	agent, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{AgentPath: agent})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Status(t.Context())
	if err == nil {
		t.Fatal("expected error")
	}
	if got := err.Error(); got != "Dotway Agent command failed" {
		t.Fatalf("unsafe error: %q", got)
	}
}

func TestServiceArgsMakeInstallExplicit(t *testing.T) {
	t.Parallel()
	agentPath := filepath.Join(t.TempDir(), "dotway-agent")
	stateDir := t.TempDir()
	c, err := New(Config{
		AgentPath: agentPath,
		StateDir:  stateDir,
		ServerURL: "https://gateway.example.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	wantInstall := strings.Join([]string{"service", "install", "--state-dir", stateDir, "--server", "https://gateway.example.test"}, " ")
	if got := strings.Join(c.serviceArgs("install"), " "); got != wantInstall {
		t.Fatalf("install args = %q want %q", got, wantInstall)
	}
	wantStart := strings.Join([]string{"service", "start", "--state-dir", stateDir}, " ")
	if got := strings.Join(c.serviceArgs("start"), " "); got != wantStart {
		t.Fatalf("start args = %q want %q", got, wantStart)
	}
}

func TestNewRejectsRelativeStateDir(t *testing.T) {
	t.Parallel()
	_, err := New(Config{AgentPath: "/tmp/dotway-agent", StateDir: "relative"})
	if err == nil {
		t.Fatal("expected relative state dir rejection")
	}
}

func TestWindowsServiceActionPreflightRequiresInstall(t *testing.T) {
	t.Parallel()
	status := Status{Service: ServiceStatus{Manager: "windows-service", Installed: false}}
	if err := serviceActionPreflight(status); !errors.Is(err, ErrBackgroundAgentNotInstalled) {
		t.Fatalf("expected background-agent-not-installed error, got %v", err)
	}
}

func TestActionErrorMessageIsSafeAndActionable(t *testing.T) {
	t.Parallel()
	got := ActionErrorMessage(ErrBackgroundAgentNotInstalled)
	want := "Background Agent is not registered. Use Repair background integration, then connect again."
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if got := ActionErrorMessage(errors.New("token=super-secret raw failure")); got != "Agent action failed. Check Diagnostics or OS permissions." {
		t.Fatalf("generic error leaked details: %q", got)
	}
}

func TestControllerStartRefusesMissingWindowsService(t *testing.T) {
	t.Setenv("DOTWAY_AGENTCTL_HELPER", "1")
	t.Setenv("DOTWAY_AGENTCTL_HELPER_MODE", "missing-windows-service")
	agent, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	controller, err := New(Config{AgentPath: agent})
	if err != nil {
		t.Fatal(err)
	}
	if err := controller.Start(t.Context()); !errors.Is(err, ErrBackgroundAgentNotInstalled) {
		t.Fatalf("expected missing-service preflight, got %v", err)
	}
}

func TestStatusConnectionSemantics(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		status    Status
		enroll    bool
		switchOn  bool
		connected bool
	}{
		{name: "fresh", status: Status{}, enroll: true},
		{name: "logged-out", status: Status{Lifecycle: Lifecycle{State: "logged_out"}}, enroll: true},
		{name: "stopped-preserves-enrollment", status: Status{Enrolled: true, Lifecycle: Lifecycle{State: "stopped"}, Service: ServiceStatus{Installed: true}}, enroll: false},
		{name: "connecting", status: Status{Enrolled: true, Lifecycle: Lifecycle{State: "connecting"}, Service: ServiceStatus{Installed: true, Running: true}}, switchOn: true},
		{name: "ready", status: Status{Enrolled: true, Lifecycle: Lifecycle{State: "ready"}, Service: ServiceStatus{Installed: true, Running: true}}, switchOn: true, connected: true},
		{name: "revoked", status: Status{Enrolled: true, Lifecycle: Lifecycle{State: "revoked"}}, enroll: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.status.NeedsEnrollment(); got != tc.enroll {
				t.Fatalf("NeedsEnrollment()=%v want %v", got, tc.enroll)
			}
			if got := tc.status.SwitchOn(); got != tc.switchOn {
				t.Fatalf("SwitchOn()=%v want %v", got, tc.switchOn)
			}
			if got := tc.status.Connected(); got != tc.connected {
				t.Fatalf("Connected()=%v want %v", got, tc.connected)
			}
		})
	}
}
