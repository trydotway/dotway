package main

import (
	"reflect"
	"strings"
	"testing"

	"dotway.dev/desktop/internal/agentctl"
)

// The core also checks a connection that works. That is no reason to show
// "Connecting" to a person whose computer is connected.
func TestSnapshotStaysConnectedWhileTheCoreChecks(t *testing.T) {
	result := AppSnapshot{State: "Connected", SwitchOn: true, ServiceRunning: true}
	applyConnectionIntent(&result, agentctl.ConnectionIntentState{Pending: true, Wanted: true})
	if result.State != "Connected" || !result.SwitchOn {
		t.Fatalf("%+v", result)
	}
}

func TestEnvironmentLabel(t *testing.T) {
	tests := []struct {
		server string
		portal string
		want   string
	}{
		{"https://mcp-uat.trydotway.com", "", "UAT"},
		{"", "https://uat.trydotway.com/portal/devices", "UAT"},
		{"https://mcp.trydotway.com", "", "mcp.trydotway.com"},
		{"", "", "Local"},
	}
	for _, tc := range tests {
		if got := environmentLabel(tc.server, tc.portal); got != tc.want {
			t.Fatalf("environmentLabel(%q,%q) = %q, want %q", tc.server, tc.portal, got, tc.want)
		}
	}
}

func TestPresentationAttentionHidesExpectedStoppedServiceMessage(t *testing.T) {
	messages := []string{
		"The background Agent service is installed but not running; start it with `dotway-agent service start`.",
		"A separate actionable warning.",
	}
	if got := presentationAttention(messages); got != "A separate actionable warning." {
		t.Fatalf("presentationAttention() = %q", got)
	}
}

func TestPresentationAttentionKeepsUnexpectedWarnings(t *testing.T) {
	message := "Gateway authentication requires attention."
	if got := presentationAttention([]string{message}); got != message {
		t.Fatalf("presentationAttention() = %q", got)
	}
}

func TestSnapshotShowsLatestIntentDuringTransition(t *testing.T) {
	for _, tc := range []struct {
		name   string
		intent agentctl.ConnectionIntentState
		state  string
		on     bool
	}{
		{"ON", agentctl.ConnectionIntentState{Pending: true, Wanted: true}, "Connecting", true},
		{"OFF", agentctl.ConnectionIntentState{Pending: true, Wanted: false}, "Disconnecting", false},
		{"enrollment", agentctl.ConnectionIntentState{Pending: true, Wanted: true, Enrolling: true}, "Signing in", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := AppSnapshot{State: "Offline"}
			applyConnectionIntent(&result, tc.intent)
			if result.State != tc.state || result.SwitchOn != tc.on || !result.ConnectionPending {
				t.Fatalf("wrong transition presentation: %+v", result)
			}
		})
	}
}

func TestSnapshotPreservesDurableAuthFailure(t *testing.T) {
	for _, state := range []string{"Sign in required", "Revoked", agentctl.PausedByPlan} {
		result := AppSnapshot{State: state}
		applyConnectionIntent(&result, agentctl.ConnectionIntentState{Failure: "Could not connect."})
		if result.State != state || result.SwitchOn || result.ConnectionPending {
			t.Fatalf("lost durable authorization failure: %+v", result)
		}
	}
}

func TestSnapshotStartFailureIsRetryable(t *testing.T) {
	result := AppSnapshot{State: "Offline", SwitchOn: true}
	applyConnectionIntent(&result, agentctl.ConnectionIntentState{Failure: "Could not start."})
	if result.State != "Needs attention" || result.SwitchOn || result.ConnectionPending || result.Detail != "Could not start." {
		t.Fatalf("start failure left busy switch: %+v", result)
	}
}

func TestEnvironmentLabelInheritsPairedGatewayOnlyWithoutOverride(t *testing.T) {
	if got := environmentLabel("", "", "https://mcp-uat.trydotway.com"); got != "UAT" {
		t.Fatalf("cached UAT gateway lost: %q", got)
	}
	if got := environmentLabel("https://prod.example.test", "", "https://mcp-uat.trydotway.com"); got != "Production" {
		t.Fatalf("cached gateway replaced explicit environment: %q", got)
	}
}

// The initial exact-release capture exposed this CLI-only instruction in the
// main window even though an empty, unenrolled profile is a normal state.
func TestFreshEnrollmentPresentationUsesDesktopWorkflow(t *testing.T) {
	const original = "This device is not enrolled; run `dotway-agent enroll` to pair it with your Dotway account."
	metadata := snapshotMetadata{
		Attention:                presentationAttention([]string{original}),
		FreshEnrollmentAttention: freshEnrollmentAttention([]string{original}),
	}
	result := AppSnapshot{State: "Not enrolled", Detail: "Verify this device from the Dotway Portal.", Attention: metadata.Attention}
	applyFreshEnrollmentPresentation(&result, metadata)
	if result.Detail != "Turn on the connection switch, then approve this device in the Dotway Portal." || result.Attention != "" {
		t.Fatalf("fresh Desktop onboarding still directs users to CLI: %+v", result)
	}
	if result.State != "Not enrolled" || result.Enrolled || result.SwitchOn || result.ConnectionPending {
		t.Fatalf("presentation changed connection state: %+v", result)
	}
	// DetailedSnapshot/export reads this original field, not the main-view
	// projection. Retain the CLI diagnostic for explicit troubleshooting.
	if metadata.Attention != original {
		t.Fatalf("explicit diagnostic detail was lost: %q", metadata.Attention)
	}
}

func TestFreshEnrollmentPresentationPreservesRealDiagnostics(t *testing.T) {
	const expected = "This device is not enrolled; run `dotway-agent enroll` to pair it with your Dotway account."
	for _, warning := range []string{
		"The local enrollment cache is invalid; check it with `dotway-agent status` and re-enroll with `dotway-agent enroll` if needed.",
		"Gateway authentication requires attention.",
		"Configuration is invalid; tools will not start until it is fixed.",
		"This device is not enrolled; the stored approval was rejected.",
	} {
		t.Run(warning, func(t *testing.T) {
			messages := []string{"  " + expected + "  ", warning}
			metadata := snapshotMetadata{Attention: presentationAttention(messages), FreshEnrollmentAttention: freshEnrollmentAttention(messages)}
			result := AppSnapshot{State: "Not enrolled", Attention: metadata.Attention}
			applyFreshEnrollmentPresentation(&result, metadata)
			if result.Attention != warning {
				t.Fatalf("real diagnostic hidden or rewritten: %q, want %q", result.Attention, warning)
			}
			if !strings.Contains(metadata.Attention, expected) || !strings.Contains(metadata.Attention, warning) {
				t.Fatalf("detailed/export diagnostic projection changed: %q", metadata.Attention)
			}
		})
	}
}

func TestFreshEnrollmentPresentationDoesNotChangeOtherStates(t *testing.T) {
	metadata := snapshotMetadata{Attention: "original warning", FreshEnrollmentAttention: "fresh projection"}
	for _, original := range []AppSnapshot{
		{State: "Sign in required", Detail: "authorization required", Attention: "original warning"},
		{State: "Revoked", Detail: "device revoked", Attention: "original warning"},
		{State: "Stopped", Detail: "profile logged out", Attention: "original warning"},
		{State: "Signing in", ConnectionPending: true, Detail: "approval pending", Attention: "original warning"},
		{State: "Not enrolled", ConnectionPending: true, Detail: "transition pending", Attention: "original warning"},
		{State: "Not enrolled", Enrolled: true, Detail: "enrolled status mismatch", Attention: "original warning"},
	} {
		result := original
		applyFreshEnrollmentPresentation(&result, metadata)
		if !reflect.DeepEqual(result, original) {
			t.Fatalf("non-fresh state changed: got %+v, want %+v", result, original)
		}
	}
}

func TestT009PendingConnectPreservesRunningAgentPhase(t *testing.T) {
	result := AppSnapshot{
		State: "Connecting", Detail: "The Agent is authenticated and waiting for routed MCP tools proof.",
		Enrolled: true, SwitchOn: true, ServiceRunning: true,
	}
	applyConnectionIntent(&result, agentctl.ConnectionIntentState{Pending: true, Wanted: true})
	if result.State != "Connecting" || result.Detail != "The Agent is authenticated and waiting for routed MCP tools proof." ||
		!result.SwitchOn || !result.ConnectionPending {
		t.Fatalf("pending intent hid the live Agent phase: %+v", result)
	}
}
