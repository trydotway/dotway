package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

func TestResolvedStateCanaryDoesNotMigrateLegacyIdentity(t *testing.T) {
	legacy := t.TempDir()
	t.Setenv("DOTB_AGENT_STATE_DIR", legacy)
	identity := []byte("synthetic legacy identity")
	if err := os.WriteFile(filepath.Join(legacy, "identity.pem"), identity, 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "canary")
	resolved, err := resolvedState(commonOptions{stateDir: target, noLegacyMigration: true})
	if err != nil || resolved != target {
		t.Fatalf("resolve canary state: path=%q err=%v", resolved, err)
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("resolving canary state touched its directory: %v", err)
	}
	if _, err := resolvedState(commonOptions{noLegacyMigration: true}); err == nil {
		t.Fatal("disabled migration without an explicit state directory")
	}

	migrationTarget := filepath.Join(t.TempDir(), "migration")
	if _, err := resolvedState(commonOptions{stateDir: migrationTarget}); err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile(filepath.Join(migrationTarget, "identity.pem"))
	if err != nil || string(copied) != string(identity) {
		t.Fatalf("default migration did not preserve its existing behavior: %v", err)
	}
}

func TestIndependentEnrollmentFlagIsConnectionOnly(t *testing.T) {
	var options commonOptions
	common := flag.NewFlagSet("service install", flag.ContinueOnError)
	addCommonFlags(common, &options)
	if common.Lookup("no-legacy-migration") != nil {
		t.Fatal("the service installer cannot persist the migration opt-out")
	}

	connect := flag.NewFlagSet("connect", flag.ContinueOnError)
	addConnectionFlags(connect, &options)
	if err := connect.Parse([]string{"--no-legacy-migration"}); err != nil || !options.noLegacyMigration {
		t.Fatalf("foreground connection did not accept the migration opt-out: %v", err)
	}
}
