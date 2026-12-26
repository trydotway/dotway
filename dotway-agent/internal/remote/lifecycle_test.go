package remote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/policy"
)

func TestLifecycleDiagnosticsAreSanitizedAndStatusEndsStopped(t *testing.T) {
	stateDir := t.TempDir()
	auditDir := t.TempDir()
	auditPath := filepath.Join(auditDir, "audit.jsonl")
	manager, err := policy.Open(filepath.Join(auditDir, "config.json"), auditPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Close() })

	states := []string{"connecting", "ready", "reconnecting", "auth_required", "revoked", "stopped"}
	for _, state := range states {
		details := map[string]any{
			"device_id":     "pcfixture00000000001",
			"reason":        "token=SENSITIVE_TOKEN Bearer SENSITIVE_BEARER",
			"authorization": "SENSITIVE_AUTH",
		}
		if err := writeLifecycleDiagnostic(stateDir, state, details, manager.Audit); err != nil {
			t.Fatalf("write %s lifecycle: %v", state, err)
		}
	}

	lifecycle, err := ReadLifecycle(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if lifecycle.State != "stopped" {
		t.Fatalf("final lifecycle state = %q, want stopped", lifecycle.State)
	}

	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SENSITIVE_TOKEN", "SENSITIVE_BEARER", "SENSITIVE_AUTH"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("lifecycle audit leaked %s", secret)
		}
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != len(states) {
		t.Fatalf("audit records = %d, want %d", len(lines), len(states))
	}
	for index, line := range lines {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode audit record %d: %v", index, err)
		}
		if record["event"] != "agent.lifecycle" || record["outcome"] != "success" {
			t.Fatalf("unexpected audit record %d: %v", index, record)
		}
		details, ok := record["details"].(map[string]any)
		if !ok || details["state"] != states[index] || details["authorization"] != "[REDACTED]" {
			t.Fatalf("unexpected diagnostic details %d: %v", index, record["details"])
		}
	}
}

func TestRunnerCancellationDuringReconnectPersistsStoppedStatus(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	stateDir := t.TempDir()
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "synthetic reconnect fixture", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	runner, err := NewRunner(Config{
		ServerURL:  server.URL,
		StateDir:   stateDir,
		MaxBackoff: time.Second,
	}, identity, registry)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx) }()

	deadline := time.Now().Add(2 * time.Second)
	for {
		lifecycle, readErr := ReadLifecycle(stateDir)
		if readErr == nil && lifecycle.State == "reconnecting" {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("runner did not enter reconnecting state: lifecycle=%+v err=%v", lifecycle, readErr)
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	select {
	case runErr := <-done:
		if !errors.Is(runErr, context.Canceled) {
			t.Fatalf("runner returned %v, want context canceled", runErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runner did not stop after cancellation")
	}

	lifecycle, err := ReadLifecycle(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if lifecycle.State != "stopped" || lifecycle.Details["reason"] != "agent_stopped" {
		t.Fatalf("final lifecycle diagnostic = %+v, want stopped/agent_stopped", lifecycle)
	}
}

// A computer that the plan does not cover waits and comes back by itself; it is
// neither signed out nor asked to sign in again.
func TestPausedByPlanWaitsAndComesBack(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	old := suspendedRetry
	suspendedRetry = 40 * time.Millisecond
	defer func() { suspendedRetry = old }()
	stateDir := t.TempDir()
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	var paused atomic.Bool
	var asked atomic.Int32
	paused.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		switch {
		case r.URL.Path == "/agent/v3/connect" && paused.Load():
			w.WriteHeader(http.StatusLocked)
		case paused.Load():
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"device access suspended","code":"DEVICE_SUSPENDED"}`))
		case r.URL.Path == "/api/v3/enrollment/status":
			_, _ = w.Write([]byte(`{"request_id":"request","status":"approved"}`))
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	if err = SavePairing(stateDir, Pairing{Server: server.URL, DeviceID: identity.DeviceID, RequestID: "request", ApprovalStatus: "approved"}); err != nil {
		t.Fatal(err)
	}
	cfg := Config{ServerURL: server.URL, StateDir: stateDir, MaxBackoff: time.Second}
	client, err := NewClient(cfg, identity)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	runner, err := NewRunner(cfg, identity, registry)
	if err != nil {
		t.Fatal(err)
	}
	for name, wait := range map[string]func(context.Context) error{"start": client.WaitUntilApproved, "connection": runner.Run} {
		paused.Store(true)
		asked.Store(0)
		done := make(chan error, 1)
		go func() { done <- wait(t.Context()) }()
		deadline := time.Now().Add(5 * time.Second)
		for asked.Load() < 3 {
			if time.Now().After(deadline) {
				t.Fatalf("%s: asked %d times", name, asked.Load())
			}
			time.Sleep(5 * time.Millisecond)
		}
		if lifecycle, _ := ReadLifecycle(stateDir); lifecycle.State != "suspended" || lifecycle.Details["reason"] != "plan_limit" {
			t.Fatalf("%s: %+v", name, lifecycle)
		}
		paused.Store(false)
		select {
		case err = <-done: // the server above ends the connection with a lost approval
			if name == "start" && err != nil || name == "connection" && !errors.Is(err, ErrRevoked) {
				t.Fatalf("%s: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not go on", name)
		}
	}
	if pairing, err := LoadPairing(stateDir); err != nil || pairing.ApprovalStatus != "approved" {
		t.Fatalf("the approval was lost: %+v %v", pairing, err)
	}
	if AuthenticationFailure(ErrSuspended) {
		t.Fatal("a pause would sign the computer out")
	}
}
