package policy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// T065: activity presentation, retention and sanitized export over
// synthetic audit records in isolated temporary directories.

func auditLine(at time.Time, event, outcome string, details any) string {
	raw, _ := json.Marshal(map[string]any{"at": at.UTC().Format(time.RFC3339Nano), "event": event, "outcome": outcome, "details": details})
	return string(raw)
}

func writeAuditFile(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

var activityBase = time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)

func TestReadActivityOrdersAcrossRotationAndBoundsLimit(t *testing.T) {
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	n := 0
	next := func() string {
		n++
		return auditLine(activityBase.Add(time.Duration(n)*time.Minute), "tool.call", "success", map[string]any{"tool": fmt.Sprintf("tool_%02d", n)})
	}
	for _, suffix := range []string{".3", ".2", ".1", ""} {
		writeAuditFile(t, audit+suffix, next(), next())
	}
	page, err := ReadActivity(audit, ActivityQuery{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if page.Files != 4 || page.Scanned != 8 || !page.Truncated || len(page.Records) != 5 || page.Limit != 5 {
		t.Fatalf("page summary %+v", page)
	}
	for i, rec := range page.Records {
		if want := fmt.Sprintf("tool_%02d", i+4); rec.Details["tool"] != want {
			t.Fatalf("record %d tool %v, want %s (oldest-to-newest order)", i, rec.Details["tool"], want)
		}
	}
	if page.Retention.RetainedFiles != 4 || page.Retention.MaxBytesPerFile != auditMaxBytes || !page.Retention.MetadataOnly {
		t.Fatalf("retention %+v", page.Retention)
	}
	if got := normalizeActivityLimit(0); got != defaultActivityLimit {
		t.Fatalf("default limit %d", got)
	}
	if got := normalizeActivityLimit(1 << 20); got != maxActivityLimit {
		t.Fatalf("limit not clamped: %d", got)
	}
}

func TestReadActivitySkipsMalformedAndOversizedLines(t *testing.T) {
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	writeAuditFile(t, audit,
		`{not json`,
		`{"at":"2026-12-03T00:00:00Z","outcome":"success"}`,
		`{"at":"yesterday","event":"tool.call","outcome":"success"}`,
		auditLine(activityBase, "tool.call", "success", map[string]any{"tool": strings.Repeat("x", 3*auditRecordMaxBytes)}),
		auditLine(activityBase.Add(time.Second), "tool.call", "success", map[string]any{"tool": "read_file"}),
	)
	page, err := ReadActivity(audit, ActivityQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if page.Skipped != 4 || len(page.Records) != 1 || page.Records[0].Details["tool"] != "read_file" {
		t.Fatalf("page %+v", page)
	}
}

func TestReadActivityBoundsOversizedFile(t *testing.T) {
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	line := auditLine(activityBase, "tool.call", "success", map[string]any{"tool": "bulk"})
	count := activityFileReadLimit/(len(line)+1) + 100
	writeAuditFile(t, audit, strings.Split(strings.TrimSuffix(strings.Repeat(line+"\n", count), "\n"), "\n")...)
	page, err := ReadActivity(audit, ActivityQuery{Limit: maxActivityLimit})
	if err != nil {
		t.Fatal(err)
	}
	if !page.Partial || page.Scanned >= count || len(page.Records) != maxActivityLimit {
		t.Fatalf("oversized file not bounded: partial=%v scanned=%d of %d records=%d", page.Partial, page.Scanned, count, len(page.Records))
	}
}

func TestReadActivityReRedactsRecordsFromOlderAgents(t *testing.T) {
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	writeAuditFile(t, audit, auditLine(activityBase, "process.start", "allowed", map[string]any{
		"note":     `curl -H "Authorization: Bearer SYNTH_LEGACY_BEARER" https://api.example.invalid`,
		"password": "SYNTH_LEGACY_PASSWORD",
		"nested":   map[string]any{"api_key": "SYNTH_LEGACY_KEY"},
	}))
	page, err := ReadActivity(audit, ActivityQuery{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(page)
	for _, secret := range []string{"SYNTH_LEGACY_BEARER", "SYNTH_LEGACY_PASSWORD", "SYNTH_LEGACY_KEY"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("activity view exposed %s: %s", secret, raw)
		}
	}
}

func TestReadActivitySinceFilter(t *testing.T) {
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	writeAuditFile(t, audit,
		auditLine(activityBase, "tool.call", "success", map[string]any{"tool": "old"}),
		auditLine(activityBase.Add(2*time.Hour), "tool.call", "success", map[string]any{"tool": "new"}),
	)
	page, err := ReadActivity(audit, ActivityQuery{Since: activityBase.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 1 || page.Records[0].Details["tool"] != "new" || page.Scanned != 2 {
		t.Fatalf("since filter %+v", page)
	}
}

func TestReadActivityIgnoresNonRegularAuditFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink fixture requires POSIX")
	}
	dir := t.TempDir()
	audit := filepath.Join(dir, "audit.jsonl")
	outside := filepath.Join(t.TempDir(), "outside.jsonl")
	writeAuditFile(t, outside, auditLine(activityBase, "tool.call", "success", map[string]any{"tool": "SYNTH_OUTSIDE"}))
	if err := os.Symlink(outside, audit+".1"); err != nil {
		t.Fatal(err)
	}
	writeAuditFile(t, audit, auditLine(activityBase.Add(time.Minute), "tool.call", "success", map[string]any{"tool": "inside"}))
	page, err := ReadActivity(audit, ActivityQuery{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(page)
	if strings.Contains(string(raw), "SYNTH_OUTSIDE") || page.IgnoredFiles != 1 || page.Files != 1 {
		t.Fatalf("symlinked audit file was followed: %s", raw)
	}
}

func TestReadActivityMissingLogIsEmptyAndReadOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "absent")
	page, err := ReadActivity(filepath.Join(dir, "audit.jsonl"), ActivityQuery{})
	if err != nil || len(page.Records) != 0 || page.Files != 0 {
		t.Fatalf("missing log: %+v err=%v", page, err)
	}
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("reading activity created audit state")
	}
}

func TestReadActivityRoundTripsManagerAudit(t *testing.T) {
	m := testManager(t)
	m.Audit("tool.call", "success", map[string]any{"tool": "list_directory", "duration_ms": 1.5})
	before, _ := os.ReadFile(m.auditPath)
	page, err := ReadActivity(m.auditPath, ActivityQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 1 || page.Records[0].Event != "tool.call" || page.Records[0].Details["tool"] != "list_directory" {
		t.Fatalf("round trip %+v", page.Records)
	}
	after, _ := os.ReadFile(m.auditPath)
	if string(before) != string(after) {
		t.Fatal("reading activity modified the audit log")
	}
}

func TestActivityExportAllowListAndPseudonyms(t *testing.T) {
	records := []ActivityRecord{
		{At: activityBase, Event: "tool.call", Outcome: "success", Details: map[string]any{
			"tool": "read_file", "duration_ms": 2.5, "actor": "synthetic-user@example.invalid", "device_id": "pc5ynth0123456789abc",
			"correlation_id": "SYNTH_CORRELATION", "note": "SYNTH_UNLISTED_CONTENT",
		}},
		{At: activityBase.Add(time.Second), Event: "path.access", Outcome: "allowed", Details: map[string]any{
			"path": "private/SYNTH_FILE_NAME.txt", "actor": "synthetic-user@example.invalid",
		}},
		{At: activityBase.Add(2 * time.Second), Event: "command.execute", Outcome: "denied", Details: map[string]any{"shell": "/usr/local/bin/zsh", "pid": float64(4242)}},
	}
	exporter := NewActivityExporter("read_file")
	out := make([]ExportedActivity, 0, len(records))
	for _, rec := range records {
		out = append(out, exporter.Export(rec))
	}
	raw, _ := json.Marshal(out)
	for _, forbidden := range []string{"synthetic-user@example.invalid", "pc5ynth0123456789abc", "SYNTH_CORRELATION", "SYNTH_UNLISTED_CONTENT", "SYNTH_FILE_NAME", "/usr/local/bin"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("export exposed %q: %s", forbidden, raw)
		}
	}
	first, second := out[0].Fields["actor"], out[1].Fields["actor"]
	if first == nil || first != second || !strings.HasPrefix(fmt.Sprint(first), "ref-") {
		t.Fatalf("actor pseudonyms not stable within one export: %v %v", first, second)
	}
	// T069-03: durations are whole milliseconds; process IDs are not exported.
	if out[0].Fields["tool"] != "read_file" || out[0].Fields["duration_ms"] != float64(3) || out[0].DroppedFields != 1 {
		t.Fatalf("allow-listed fields: %+v", out[0])
	}
	if out[1].Fields["path"] != "[path]" || out[2].Fields["shell"] != "zsh" || out[2].Fields["pid"] != nil || out[2].DroppedFields != 1 {
		t.Fatalf("path/shell handling: %+v %+v", out[1], out[2])
	}
	if other := NewActivityExporter().Export(records[0]); other.Fields["actor"] == first {
		t.Fatal("pseudonyms are linkable across separate exports")
	}
}
