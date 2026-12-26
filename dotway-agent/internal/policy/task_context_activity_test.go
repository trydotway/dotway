package policy

import (
	"path/filepath"
	"testing"
	"time"
)

func TestTaskContextRetiredIsShareSafe(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	m, err := Open(filepath.Join(dir, "config.json"), path)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close() // Windows cannot remove an open file
	m.AuditTaskContextRetired("local_stop", 5, 2, 3, 1, 9, 12*time.Millisecond)
	m.AuditTaskContextRetired("Private wording", 0, 0, 0, 0, 0, 0)
	page, err := ReadActivity(path, ActivityQuery{Limit: 10, Event: TaskContextEvent})
	if err != nil || len(page.Records) != 2 {
		t.Fatalf("%+v %v", page, err)
	}
	seen := map[any]map[string]any{}
	for _, rec := range page.Records {
		out := NewActivityExporter().Export(rec)
		if out.Event != TaskContextEvent || out.DroppedFields != 0 {
			t.Fatalf("%+v", out)
		}
		seen[out.Fields["reason"]] = out.Fields
	}
	stop := seen["local_stop"]
	if stop["accepted"] != 5.0 || stop["rejected"] != 2.0 || stop["revision"] != 9.0 || stop["render_ms"] != 12.0 || seen["other"] == nil {
		t.Fatalf("%+v", seen)
	}
}
