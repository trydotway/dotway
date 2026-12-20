package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/policy"
	platformservice "dotway.dev/agent/internal/service"
)

// T067: operator-facing configuration check and explicit recovery.

var configNow = time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)

// recoverableConfig commits a restrictive policy (creating its last-known-good
// snapshot through the normal save path) and then corrupts the live file.
func recoverableConfig(t *testing.T, corrupt bool) (dir, path, allowed string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, "config.json")
	allowed = t.TempDir()
	m, err := policy.Open(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Set("allowedDirectories", []string{allowed}); err != nil {
		t.Fatal(err)
	}
	m.Close()
	if corrupt {
		if err = os.WriteFile(path, []byte(`{"allowedDirectories": [`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, path, allowed
}

func dirSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		out[e.Name()] = string(raw)
	}
	return out
}

func TestConfigRecoverDryRunIsReadOnly(t *testing.T) {
	dir, path, allowed := recoverableConfig(t, true)
	before := dirSnapshot(t, dir)
	var out bytes.Buffer
	if err := runConfigCommand(&out, path, []string{"recover"}, configNow); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"restore_last_good", "1 allowed directories", "--apply", "Nothing was changed"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("dry run lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), allowed) {
		t.Fatal("dry run exposed a configured directory")
	}
	after := dirSnapshot(t, dir)
	if len(before) != len(after) {
		t.Fatal("dry run changed the configuration directory")
	}
	for name, content := range before {
		if after[name] != content {
			t.Fatalf("dry run modified %s", name)
		}
	}
}

func TestConfigRecoverApplyRestoresAndExplainsRestart(t *testing.T) {
	dir, path, _ := recoverableConfig(t, true)
	var out bytes.Buffer
	// T069-02: --apply restores only the plan the operator reviewed.
	if err := runConfigCommand(&out, path, []string{"recover", "--apply"}, configNow); err == nil || !strings.Contains(err.Error(), "--plan") {
		t.Fatalf("apply without a reviewed plan: %v", err)
	}
	var dry bytes.Buffer
	if err := runConfigCommand(&dry, path, []string{"recover", "--json"}, configNow); err != nil {
		t.Fatal(err)
	}
	var plan policy.RecoveryPlan
	if err := json.Unmarshal(dry.Bytes(), &plan); err != nil || plan.ID == "" {
		t.Fatalf("dry run did not expose a plan ID: %v %s", err, dry.String())
	}
	if err := runConfigCommand(&out, path, []string{"recover", "--apply", "--plan", plan.ID}, configNow); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Restored the last-known-good configuration") || !strings.Contains(out.String(), "Restart the Dotway Agent") {
		t.Fatalf("apply output:\n%s", out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json.invalid-20261203T000000Z")); err != nil {
		t.Fatal("corrupt configuration was not preserved")
	}
	m, err := policy.Open(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatalf("restored configuration does not load: %v", err)
	}
	m.Close()
}

func TestConfigRecoverRefusesLoadingConfig(t *testing.T) {
	dir, path, _ := recoverableConfig(t, false)
	before := dirSnapshot(t, dir)
	var out bytes.Buffer
	planID := policy.PlanConfigRecovery(path).ID
	if err := runConfigCommand(&out, path, []string{"recover", "--apply", "--plan", planID}, configNow); err == nil {
		t.Fatal("recovery replaced a loading configuration")
	}
	if after := dirSnapshot(t, dir); after["config.json"] != before["config.json"] {
		t.Fatal("refused recovery changed the configuration")
	}
}

func TestConfigCheckJSONIsPureAndValueFree(t *testing.T) {
	_, path, allowed := recoverableConfig(t, true)
	var out bytes.Buffer
	if err := runConfigCommand(&out, path, []string{"check", "--json"}, configNow); err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Config   policy.ConfigReport `json:"config"`
		Recovery policy.RecoveryPlan `json:"recovery"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("config check --json is not pure JSON: %v\n%s", err, out.String())
	}
	if parsed.Config.State != "invalid" || parsed.Recovery.Action != "restore_last_good" {
		t.Fatalf("check result %+v", parsed)
	}
	if strings.Contains(out.String(), allowed) {
		t.Fatal("config check exposed a configured directory")
	}
	var help bytes.Buffer
	usage(&help, false)
	if !strings.Contains(help.String(), "dotway-agent config check|recover [--apply --plan ID] [--json]") {
		t.Fatal("help does not document config check/recover")
	}
}

func TestConfigGetSetUsesCompareAndSetRevision(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	var get bytes.Buffer
	if err := runConfigCommand(&get, path, []string{"get", "--json"}, configNow); err != nil {
		t.Fatal(err)
	}
	var initial map[string]any
	if err := json.Unmarshal(get.Bytes(), &initial); err != nil {
		t.Fatalf("config get is not JSON: %v\n%s", err, get.String())
	}
	revision, _ := initial["configRevision"].(string)
	if !strings.HasPrefix(revision, "sha256:") {
		t.Fatalf("missing config revision: %#v", initial)
	}

	var updated bytes.Buffer
	if err := runConfigCommand(&updated, path, []string{
		"set", "--expected-revision", revision, "--json", "telemetryEnabled", "true",
	}, configNow); err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(updated.Bytes(), &result); err != nil {
		t.Fatalf("config set is not JSON: %v\n%s", err, updated.String())
	}
	newRevision, _ := result["revision"].(string)
	if newRevision == "" || newRevision == revision || result["updated"] != true {
		t.Fatalf("unexpected update result: %#v", result)
	}

	if err := runConfigCommand(&bytes.Buffer{}, path, []string{
		"set", "--expected-revision", revision, "telemetryEnabled", "false",
	}, configNow); !errors.Is(err, policy.ErrConfigRevisionConflict) {
		t.Fatalf("stale config write err=%v", err)
	}
	manager, err := policy.Open(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if !manager.Config().TelemetryEnabled || manager.Revision() != newRevision {
		t.Fatalf("stale write changed policy: config=%+v revision=%q", manager.Config(), manager.Revision())
	}
}

func TestConfigSetParsesTypedAndPlainValues(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	for _, args := range [][]string{
		{"set", "fileReadLineLimit", "2048"},
		{"set", "blockedCommands", `["forbidden","shutdown"]`},
		{"set", "defaultShell", "/bin/zsh"},
	} {
		if err := runConfigCommand(&bytes.Buffer{}, path, args, configNow); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	manager, err := policy.Open(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	cfg := manager.Config()
	if cfg.FileReadLineLimit != 2048 || cfg.DefaultShell != "/bin/zsh" || len(cfg.BlockedCommands) != 2 {
		t.Fatalf("typed config values not preserved: %+v", cfg)
	}
}

func TestDiagnosticsReportsRecoveryOption(t *testing.T) {
	dir, path, allowed := recoverableConfig(t, true)
	before := dirSnapshot(t, dir)
	rep := collectDiagnostics(diagnosticsInput{
		stateDir: filepath.Join(dir, "state"), configPath: path, auditPath: filepath.Join(dir, "audit.jsonl"),
		service: func() (platformservice.Status, error) { return platformservice.Status{}, nil },
	})
	if rep.Recovery.Action != "restore_last_good" || !containsText(rep.Attention, "dotway-agent config recover") {
		t.Fatalf("recovery not surfaced: %+v %v", rep.Recovery, rep.Attention)
	}
	var text bytes.Buffer
	renderDiagnosticsText(&text, rep)
	raw, _ := json.Marshal(rep)
	if strings.Contains(text.String()+string(raw), allowed) {
		t.Fatal("diagnostics exposed last-known-good configuration values")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	rep = collectDiagnostics(diagnosticsInput{stateDir: filepath.Join(dir, "state"), configPath: path, auditPath: filepath.Join(dir, "audit.jsonl")})
	text.Reset()
	renderDiagnosticsText(&text, rep)
	if strings.Contains(text.String(), "defaults are written on first tool use") || !containsText(rep.Attention, "will not start") {
		t.Fatalf("missing config with a last-good copy misreported:\n%s", text.String())
	}
	delete(before, "config.json")
	after := dirSnapshot(t, dir)
	for name, content := range before {
		if after[name] != content {
			t.Fatalf("diagnostics modified %s", name)
		}
	}
}
