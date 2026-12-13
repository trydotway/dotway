package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// T065: local activity presentation and share-safe export.

func activityFixture(t *testing.T) string {
	t.Helper()
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	at := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	lines := []string{
		`{"at":"` + at + `","event":"tool.call","outcome":"success","details":{"tool":"read_file","duration_ms":1.25,"device_id":"pc5ynth0123456789abc","actor":"synthetic-user@example.invalid"}}`,
		`{"at":"` + at + `","event":"path.access","outcome":"allowed","details":{"path":"private/SYNTH_FILE_NAME.txt"}}`,
		`not json`,
	}
	if err := os.WriteFile(audit, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return audit
}

func TestActivityHumanViewMasksIdentifiers(t *testing.T) {
	var out bytes.Buffer
	if err := writeActivity(&out, activityFixture(t), activityOptions{}); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"Dotway activity", "read_file", "pc5y...9abc", "retention 4 files", "1 skipped"} {
		if !strings.Contains(text, want) {
			t.Fatalf("activity view lacks %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"pc5ynth0123456789abc", "synthetic-user@example.invalid"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("activity view exposed %q", forbidden)
		}
	}
}

func TestActivityJSONIsPureJSON(t *testing.T) {
	var out bytes.Buffer
	if err := writeActivity(&out, activityFixture(t), activityOptions{asJSON: true}); err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("activity --json is not pure JSON: %v\n%s", err, out.String())
	}
	if records, _ := parsed["records"].([]any); len(records) != 2 {
		t.Fatalf("records: %v", parsed["records"])
	}
	if strings.Contains(out.String(), "pc5ynth0123456789abc") {
		t.Fatal("activity --json exposed a full device ID")
	}
}

func TestActivityExportIsShareSafeJSONL(t *testing.T) {
	var out bytes.Buffer
	if err := writeActivity(&out, activityFixture(t), activityOptions{export: true}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected header plus 2 records, got %d lines", len(lines))
	}
	var header map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &header); err != nil || header["type"] != "dotway-activity-export" || header["records"] != float64(2) || header["skipped"] != float64(1) {
		t.Fatalf("export header %v err=%v", header, err)
	}
	for _, line := range lines[1:] {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("export line is not JSON: %q", line)
		}
	}
	for _, forbidden := range []string{"pc5ynth0123456789abc", "synthetic-user@example.invalid", "SYNTH_FILE_NAME"} {
		if strings.Contains(out.String(), forbidden) {
			t.Fatalf("export exposed %q", forbidden)
		}
	}
}

func TestActivityRejectsConflictingModesAndBadSince(t *testing.T) {
	var out bytes.Buffer
	if err := writeActivity(&out, activityFixture(t), activityOptions{asJSON: true, export: true}); err == nil {
		t.Fatal("--json and --export together were accepted")
	}
	if _, err := parseActivityArgs([]string{"--since", "-1h"}); err == nil {
		t.Fatal("negative --since was accepted")
	}
	opts, err := parseActivityArgs([]string{"--limit", "7", "--since", "2h", "--export"})
	if err != nil || opts.limit != 7 || opts.since != 2*time.Hour || !opts.export {
		t.Fatalf("parsed %+v err=%v", opts, err)
	}
	var help bytes.Buffer
	usage(&help, false)
	if !strings.Contains(help.String(), "dotway-agent activity [--limit N] [--since DURATION] [--json|--export]") {
		t.Fatal("help does not document activity")
	}
}
