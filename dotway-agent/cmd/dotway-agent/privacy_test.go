package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/policy"
)

// T069-04: diagnostics is the shareable projection; config check/recover stay
// the operational local view that the operator needs to act.
func TestDiagnosticsIsAMinimalShareableProjection(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(t.TempDir(), "SYNTH_PRIVATE_DIR")
	path := filepath.Join(dir, "config.json")
	m, err := policy.Open(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Set("allowedDirectories", []string{t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	m.Close()
	if err = os.WriteFile(path, []byte(`{"allowedDirectories": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	plan := policy.PlanConfigRecovery(path)
	rep := collectDiagnostics(diagnosticsInput{stateDir: filepath.Join(dir, "state"), configPath: path, auditPath: filepath.Join(dir, "audit.jsonl"), home: home})
	var text bytes.Buffer
	renderDiagnosticsText(&text, rep)
	raw, _ := json.Marshal(rep)
	for _, out := range []string{string(raw), text.String()} {
		for _, forbidden := range []string{"SYNTH_PRIVATE_DIR", plan.ID, plan.LastGood.SHA256} {
			if strings.Contains(out, forbidden) {
				t.Fatalf("diagnostics exposed %q:\n%s", forbidden, out)
			}
		}
	}
	if rep.Recovery.Action != "restore_last_good" || rep.Recovery.ReasonCode != "invalid_config" || !rep.Recovery.LastGood.Valid {
		t.Fatalf("recovery summary lost its decision: %+v", rep.Recovery)
	}
	if rep.Config.Path != roleConfigFile {
		t.Fatalf("config path not reduced to a role label: %q", rep.Config.Path)
	}
	var check bytes.Buffer
	if err = runConfigCommand(&check, path, []string{"recover"}, time.Now()); err != nil || !strings.Contains(check.String(), plan.ID) {
		t.Fatalf("operational recovery view lost the plan ID: %v\n%s", err, check.String())
	}
}

// T069-04: the local views state accurately what they contain.
func TestPrivacyStatementsAreAccurate(t *testing.T) {
	if strings.Contains(diagnosticsPrivacy, "relative paths") || strings.Contains(activityPrivacy, "relative paths)") {
		t.Fatal("privacy statements still promise relative paths only")
	}
	if !strings.Contains(activityPrivacy, "full paths when no allowedDirectories") {
		t.Fatalf("activity privacy statement does not disclose full paths: %q", activityPrivacy)
	}
}

// T069-03: the export header scopes the privacy promise and minimizes time.
func TestActivityExportHeaderScopesItsPromise(t *testing.T) {
	var out bytes.Buffer
	now := time.Date(2026, 12, 3, 4, 5, 6, 0, time.UTC)
	if err := writeActivity(&out, activityFixture(t), activityOptions{export: true, now: now}); err != nil {
		t.Fatal(err)
	}
	var header map[string]any
	if err := json.Unmarshal([]byte(strings.SplitN(out.String(), "\n", 2)[0]), &header); err != nil {
		t.Fatal(err)
	}
	if header["generated_at"] != "2026-12-03T04:05:00Z" || header["timestamps"] != "minute" || header["free_text"] != "never" {
		t.Fatalf("export header does not state its minimization: %v", header)
	}
	if privacy, _ := header["privacy"].(string); !strings.Contains(privacy, "codes") {
		t.Fatalf("export header lacks a scoped privacy statement: %v", header["privacy"])
	}
}

// T069-04 (final review): operator-chosen names below the home directory and
// basenames outside it are not shareable; only fixed role labels are shown,
// while the operational configuration view keeps the actionable path.
func TestShareableDiagnosticsUseFixedRoleLabels(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	stateDir := filepath.Join(home, "SYNTH_CHOSEN_STATE_NAME")
	configPath := filepath.Join(home, "SYNTH_CHOSEN_FOLDER", "SYNTH_CHOSEN_CONFIG.json")
	auditPath := filepath.Join(outside, "SYNTH_OUTSIDE_AUDIT.jsonl")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(`{"configVersion":1,"blockedCommands":[],"allowedDirectories":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rep := collectDiagnostics(diagnosticsInput{stateDir: stateDir, configPath: configPath, auditPath: auditPath, home: home})
	var text bytes.Buffer
	renderDiagnosticsText(&text, rep)
	raw, _ := json.Marshal(rep)
	for _, out := range []string{string(raw), text.String()} {
		for _, forbidden := range []string{"SYNTH_CHOSEN_STATE_NAME", "SYNTH_CHOSEN_FOLDER", "SYNTH_CHOSEN_CONFIG", "SYNTH_OUTSIDE_AUDIT", "outside home", home, outside} {
			if strings.Contains(out, forbidden) {
				t.Fatalf("shareable diagnostics exposed %q:\n%s", forbidden, out)
			}
		}
	}
	if rep.StateDir != roleStateDir || rep.Config.Path != roleConfigFile || rep.Audit.Path != roleAuditLog {
		t.Fatalf("role labels: state %q config %q audit %q", rep.StateDir, rep.Config.Path, rep.Audit.Path)
	}
	var check bytes.Buffer
	if err := runConfigCommand(&check, configPath, []string{"check"}, time.Now()); err != nil || !strings.Contains(check.String(), "SYNTH_CHOSEN_CONFIG.json") {
		t.Fatalf("operational config view lost the actionable path: %v\n%s", err, check.String())
	}
}
