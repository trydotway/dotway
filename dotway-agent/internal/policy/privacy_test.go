package policy

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// T069-03: the share-safe export emits typed codes and validated values only;
// free text is never exported, and metadata is minimized.
func TestExportUsesTypedCodesAndDropsFreeText(t *testing.T) {
	at := time.Date(2026, 12, 3, 4, 5, 6, 789000000, time.UTC)
	records := []ActivityRecord{
		{At: at, Event: "tool.call", Outcome: "success", Details: map[string]any{"tool": "read_file", "duration_ms": 12.6, "reason": "SYNTH private project note", "pid": float64(4242), "key": "allowedDirectories"}},
		{At: at, Event: "SYNTH.custom-private", Outcome: "SYNTH odd outcome", Details: map[string]any{"tool": "SYNTH Tool With Spaces"}},
		{At: at, Event: "agent.lifecycle", Outcome: "error", Details: map[string]any{"state": "degraded", "reason": "dial tcp SYNTH_HOST:443: refused", "write_error": "open /home/SYNTH_USER/state: denied"}},
		{At: at, Event: "path.access", Outcome: "denied", Details: map[string]any{"reason": "invalid path"}},
		{At: at, Event: "config.update", Outcome: "allowed", Details: map[string]any{"key": "SYNTH_UNOWNED_KEY"}},
		{At: at, Event: "command.execute", Outcome: "allowed", Details: map[string]any{"shell": "/opt/SYNTH/custom-shell"}},
		{At: at, Event: "config.recover", Outcome: "restored", Details: map[string]any{"reason": "invalid_config"}},
	}
	e := NewActivityExporter("read_file")
	out := make([]ExportedActivity, 0, len(records))
	for _, rec := range records {
		out = append(out, e.Export(rec))
	}
	raw, _ := json.Marshal(out)
	for _, forbidden := range []string{"SYNTH", "4242"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("export carried free text or local identifiers (%q): %s", forbidden, raw)
		}
	}
	want := time.Date(2026, 12, 3, 4, 5, 0, 0, time.UTC)
	for _, rec := range out {
		if !rec.At.Equal(want) {
			t.Fatalf("export timestamp not minimized to the minute: %v", rec.At)
		}
	}
	if f := out[0].Fields; out[0].Event != "tool.call" || f["tool"] != "read_file" || f["duration_ms"] != float64(13) || f["key"] != "allowedDirectories" || f["reason"] != "other" || f["pid"] != nil {
		t.Fatalf("tool record: %+v", out[0])
	}
	// Closed sets (final review): unknown tool names and reasons become "other".
	if out[1].Event != "other" || out[1].Outcome != "other" || out[1].Fields["tool"] != "other" {
		t.Fatalf("unknown event, outcome and malformed tool name not collapsed: %+v", out[1])
	}
	if f := out[2].Fields; f["state"] != "degraded" || f["reason"] != "other" || f["write_error"] != nil {
		t.Fatalf("lifecycle record: %+v", out[2])
	}
	if out[3].Fields["reason"] != "invalid_path" {
		t.Fatalf("legacy reason text not mapped to its code: %+v", out[3])
	}
	if out[4].Fields["key"] != nil || out[5].Fields["shell"] != "other" {
		t.Fatalf("unowned key or custom shell exported: %+v %+v", out[4], out[5])
	}
	if out[6].Event != "config.recover" || out[6].Outcome != "restored" || out[6].Fields["reason"] != "invalid_config" {
		t.Fatalf("recovery outcome not exported as codes: %+v", out[6])
	}
}

// T069-04: denials are audited with fixed reason codes, never the raw input.
func TestDeniedAccessAuditUsesReasonCodes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	m, err := openAt(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Set("allowedDirectories", []string{t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "SYNTH_PRIVATE_NAME.txt")
	if err = m.CheckPath(outside); err == nil {
		t.Fatal("path outside allowedDirectories was allowed")
	}
	if err = m.CheckCommandForShell("echo SYNTH_COMMAND_TEXT", "/usr/bin/fish"); err == nil {
		t.Fatal("restricted mode accepted an unsupported shell")
	}
	raw := string(readBytes(t, filepath.Join(dir, "audit.jsonl")))
	if strings.Contains(raw, "SYNTH_PRIVATE_NAME") || strings.Contains(raw, "SYNTH_COMMAND_TEXT") {
		t.Fatalf("audit recorded raw denied input: %s", raw)
	}
	page, err := ReadActivity(filepath.Join(dir, "audit.jsonl"), ActivityQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	for _, rec := range page.Records {
		if rec.Outcome == "denied" {
			reason, _ := rec.Details["reason"].(string)
			reasons[rec.Event] = reason
		}
	}
	if reasons["path.access"] != "outside_allowed_directories" || reasons["command.execute"] != "unsupported_shell" {
		t.Fatalf("denials not audited with reason codes: %v", reasons)
	}
}
