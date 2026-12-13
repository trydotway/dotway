package policy

import (
	"path/filepath"
	"testing"
	"time"
)

func TestDesktopActivityKeepsPhaseAndMillisecondWithoutPayload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	manager, err := Open(filepath.Join(dir, "config.json"), path)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	manager.Audit(DesktopModeEvent, "success", map[string]any{"scope_mode": "legacy_opt_in"})
	at := time.Date(2026, 12, 9, 5, 0, 1, 234567000, time.UTC)
	manager.AuditDesktopAction("click", "dispatched", "aabbccdd001122334455667788990011", "enforced", true, at)
	manager.Audit("tool.call", "success", map[string]any{"tool": "screen.capture"})
	manager.AuditDesktopAction("user data", "verified", "private path", "enforced", false, at)
	manager.AuditDesktopAction("verify", "verified", "private path", "enforced", false, at.Add(time.Millisecond))
	page, err := ReadDesktopActivity(path, ActivityQuery{Limit: 5})
	if err != nil || page.LastAgentMode != "legacy_opt_in" || len(page.Records) != 2 {
		t.Fatalf("desktop activity: %+v / %v", page, err)
	}
	first, second := page.Records[0], page.Records[1]
	if !first.At.Equal(at.Truncate(time.Millisecond)) || first.Phase != "dispatched" ||
		first.Scope != "aabbccdd" || !first.Dispatched || second.Phase != "verified" || second.Scope != "" {
		t.Fatalf("desktop activity records: %+v", page.Records)
	}
	all, err := ReadActivity(path, ActivityQuery{Event: DesktopActionEvent})
	if err != nil || len(all.Records) != 2 {
		t.Fatalf("filtered audit: %+v / %v", all, err)
	}
	exported := NewActivityExporter().Export(all.Records[0])
	if exported.Event != DesktopActionEvent || exported.Outcome != "dispatched" ||
		exported.Fields["action"] != "click" || exported.Fields["scope"] != nil ||
		exported.Fields["finished_at"] != nil || exported.At.Nanosecond() != 0 {
		t.Fatalf("unsafe share-safe export: %+v", exported)
	}
}
