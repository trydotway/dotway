package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dotway.dev/agent/internal/contracts"
	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/remote"
	platformservice "dotway.dev/agent/internal/service"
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

func TestParseServiceScope(t *testing.T) {
	for _, raw := range []string{"", "user", " USER "} {
		if system, err := parseServiceScope(raw); err != nil || system {
			t.Fatalf("parseServiceScope(%q)=%t,%v; want user", raw, system, err)
		}
	}
	for _, raw := range []string{"system", " SYSTEM "} {
		if system, err := parseServiceScope(raw); err != nil || !system {
			t.Fatalf("parseServiceScope(%q)=%t,%v; want system", raw, system, err)
		}
	}
	if _, err := parseServiceScope("machine"); err == nil {
		t.Fatal("unsupported service scope was accepted")
	}
}

func TestSystemServiceStateMustMatchVerifiedRegistration(t *testing.T) {
	registered := filepath.Join(t.TempDir(), "system-state")
	previous := currentSystemRegistration
	currentSystemRegistration = func(context.Context) (platformservice.SystemRegistration, error) {
		return platformservice.SystemRegistration{Schema: 1, Installed: true, Scope: "system", StateDir: registered}, nil
	}
	t.Cleanup(func() { currentSystemRegistration = previous })

	for _, explicit := range []string{"", registered, filepath.Join(registered, ".")} {
		got, err := serviceStateDir(explicit, true)
		if err != nil || got != filepath.Clean(registered) {
			t.Fatalf("serviceStateDir(%q)=%q,%v; want %q", explicit, got, err, filepath.Clean(registered))
		}
	}
	other := filepath.Join(t.TempDir(), "other-state")
	if _, err := serviceStateDir(other, true); err == nil {
		t.Fatal("system service accepted a state directory that differs from its verified registration")
	}
}

func TestSystemServiceStateRequiresInstalledRegistration(t *testing.T) {
	previous := currentSystemRegistration
	currentSystemRegistration = func(context.Context) (platformservice.SystemRegistration, error) {
		return platformservice.SystemRegistration{Schema: 1, Scope: "system"}, nil
	}
	t.Cleanup(func() { currentSystemRegistration = previous })
	if _, err := serviceStateDir("", true); err == nil {
		t.Fatal("missing system service registration was accepted")
	}
}

func TestPrepareRemoteDisconnectPreservesLocalState(t *testing.T) {
	state := t.TempDir()
	marker := filepath.Join(state, "identity-fixture")
	if err := os.WriteFile(marker, []byte("preserve-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareRemoteDisconnect(state); err != nil {
		t.Fatal(err)
	}
	intent, err := remote.ReadConnectionIntent(state)
	if err != nil || intent.Desired != "stopped" {
		t.Fatalf("connection intent=%q err=%v, want stopped", intent.Desired, err)
	}
	payload, err := os.ReadFile(filepath.Join(state, "lifecycle.json"))
	if err != nil {
		t.Fatal(err)
	}
	var lifecycle map[string]any
	if err = json.Unmarshal(payload, &lifecycle); err != nil {
		t.Fatal(err)
	}
	details, _ := lifecycle["details"].(map[string]any)
	if lifecycle["state"] != "stopping" || details["reason"] != "remote_agent_disconnect" ||
		details["operating_system_shutdown"] != false || details["enrollment_preserved"] != true {
		t.Fatalf("remote disconnect lifecycle=%+v", lifecycle)
	}
	preserved, err := os.ReadFile(marker)
	if err != nil || string(preserved) != "preserve-me" {
		t.Fatalf("identity fixture=%q err=%v", preserved, err)
	}
}

func TestShutdownIsRemoteRegistryOnly(t *testing.T) {
	ctx := context.Background()
	localState := t.TempDir()
	local, err := registryForSession(ctx, localState)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = local.Call(ctx, "shutdown", map[string]any{}); err == nil {
		t.Fatal("local serve registry exposed remote Agent shutdown")
	}
	if _, err = remote.ReadConnectionIntent(localState); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local registry call changed connection intent: %v", err)
	}

	remoteState := t.TempDir()
	remoteRegistry, err := remoteRegistryForSession(ctx, remoteState)
	if err != nil {
		t.Fatal(err)
	}
	catalog := map[string]string{}
	for _, tool := range remoteRegistry.Tools() {
		catalog[tool.Name] = tool.Description
	}
	if !strings.Contains(strings.ToLower(catalog["shutdown"]), "does not shut down") {
		t.Fatalf("remote registry shutdown description is ambiguous: %q", catalog["shutdown"])
	}
	conditional, err := contracts.LoadConditional()
	if err != nil {
		t.Fatal(err)
	}
	contract := map[string]string{}
	for _, tool := range conditional {
		contract[tool.Name] = tool.Description
	}
	if contract["shutdown"] == "" || contract["system_shutdown"] == "" || contract["shutdown"] == contract["system_shutdown"] {
		t.Fatalf("conditional contract does not distinguish shutdown tools: shutdown=%q system_shutdown=%q", contract["shutdown"], contract["system_shutdown"])
	}
	result, err := remoteRegistry.Call(ctx, "shutdown", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	out, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("remote shutdown result type=%T", result)
	}
	if action := engine.TakePostResponseAction(out); action != engine.PostResponseDisconnectSession {
		t.Fatalf("remote shutdown action=%q", action)
	}
	intent, err := remote.ReadConnectionIntent(remoteState)
	if err != nil || intent.Desired != "stopped" {
		t.Fatalf("remote shutdown intent=%q err=%v", intent.Desired, err)
	}
}

func TestServeVerifyGoldenChecksEmbeddedReleaseContract(t *testing.T) {
	out, err := captureStdout(t, func() error {
		return serve([]string{"--verify-golden"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != "Dotway golden contract verified\n" {
		t.Fatalf("serve --verify-golden output=%q", out)
	}
}

func TestHelpFlagIsTheHelpCommand(t *testing.T) {
	for _, flag := range []string{"--help", "-help", "-h"} {
		if command, args := splitCommand([]string{flag}); command != "help" || len(args) != 0 {
			t.Errorf("%s runs %q %q", flag, command, args)
		}
	}
	if command, _ := splitCommand([]string{"--listen", "127.0.0.1:0"}); command != "serve" {
		t.Errorf("--listen runs %q", command)
	}
	if command, args := splitCommand([]string{"status", "--help"}); command != "status" || len(args) != 1 {
		t.Errorf("status --help runs %q %q", command, args)
	}
}
