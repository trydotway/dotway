package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"dotway.dev/agent/internal/remote"
)

func TestLoggedOutProfileDoesNotMigrateAgain(t *testing.T) {
	legacy, state := t.TempDir(), t.TempDir()
	t.Setenv("DOTB_AGENT_STATE_DIR", legacy)
	if _, err := remote.LoadOrCreateIdentity(legacy, true); err != nil {
		t.Fatal(err)
	}
	for _, lifecycle := range []string{"logged_out", "not_enrolled"} {
		if err := remote.WriteLifecycle(state, lifecycle, nil); err != nil {
			t.Fatal(err)
		}
		got, err := resolvedState(commonOptions{stateDir: state, server: "https://gateway.example.test"})
		if err != nil || got != state {
			t.Fatalf("state=%s err=%v", got, err)
		}
		if _, err = os.Stat(filepath.Join(state, "identity.pem")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("restored logged-out profile: %v", err)
		}
	}
}

func TestServiceRunHonorsStoppedIntentWithoutEnrollmentOrNetwork(t *testing.T) {
	legacy, state := t.TempDir(), t.TempDir()
	t.Setenv("DOTB_AGENT_STATE_DIR", legacy)
	if _, err := remote.LoadOrCreateIdentity(legacy, true); err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteConnectionIntent(state, "stopped"); err != nil {
		t.Fatal(err)
	}
	if err := serviceRun([]string{"--state-dir", state, "--server", "http://127.0.0.1:1"}); err != nil {
		t.Fatal(err)
	}
	value, err := remote.ReadLifecycle(state)
	if err != nil || value.State != "stopped" {
		t.Fatalf("lifecycle=%s err=%v", value.State, err)
	}
	if _, err = os.Stat(filepath.Join(state, "identity.pem")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("OFF migrated identity: %v", err)
	}
}

func TestRunRemotePersistsMismatchBeforeReturningAuthExit(t *testing.T) {
	state := t.TempDir()
	if _, err := remote.LoadOrCreateIdentity(state, true); err != nil {
		t.Fatal(err)
	}
	if err := remote.SavePairing(state, remote.Pairing{Server: "http://127.0.0.1:1", DeviceID: "pc111111111111111111", RequestID: "fixture"}); err != nil {
		t.Fatal(err)
	}
	err := runRemote(context.Background(), commonOptions{stateDir: state, server: "http://127.0.0.1:1", noLegacyMigration: true})
	if !errors.Is(err, remote.ErrIdentityMismatch) {
		t.Fatalf("mismatch returned %v", err)
	}
	value, readErr := remote.ReadLifecycle(state)
	if readErr != nil || value.State != "auth_required" || value.Details["reason"] != "identity_pairing_mismatch" {
		t.Fatalf("durable auth state=%+v err=%v", value, readErr)
	}
	if runtime.GOOS == "linux" && commandExitCode("service-run", err) != 78 {
		t.Fatal("permanent auth did not return exit78")
	}
}

func TestServiceRunMissingIdentityRequiresAction(t *testing.T) {
	state := t.TempDir()
	t.Setenv("DOTB_AGENT_STATE_DIR", t.TempDir())
	if err := remote.WriteConnectionIntent(state, "connected"); err != nil {
		t.Fatal(err)
	}
	err := serviceRun([]string{"--state-dir", state, "--server", "http://127.0.0.1:1"})
	if runtime.GOOS == "linux" && !errors.Is(err, remote.ErrApprovalRequired) {
		t.Fatalf("got %v", err)
	}
	value, readErr := remote.ReadLifecycle(state)
	if readErr != nil || value.State != "auth_required" {
		t.Fatalf("state=%s err=%v", value.State, readErr)
	}
}
