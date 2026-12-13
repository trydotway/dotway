package tools

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"dotway.dev/agent/internal/policy"
)

func TestDesktopUseV2BatchTimeoutCoversItsOwnWaits(t *testing.T) {
	wait := func(ms float64) map[string]any {
		return map[string]any{"type": "wait_for", "condition": map[string]any{"title_contains": "Save As"}, "timeout_ms": ms}
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		want time.Duration
	}{
		{"default without waits", map[string]any{"contract": float64(2), "actions": []any{map[string]any{"type": "key", "keys": "f12"}}}, 10 * time.Second},
		{"short wait keeps default", map[string]any{"contract": float64(2), "actions": []any{map[string]any{"type": "key", "keys": "f12"}, wait(5000)}}, 10 * time.Second},
		{"long wait widens", map[string]any{"contract": float64(2), "actions": []any{map[string]any{"type": "key", "keys": "f12"}, wait(25000)}}, 28 * time.Second},
		{"widening is capped", map[string]any{"contract": float64(2), "actions": []any{wait(20000), wait(20000)}}, 30 * time.Second},
		{"explicit timeout wins", map[string]any{"contract": float64(2), "timeout_ms": float64(4000), "actions": []any{wait(25000)}}, 4 * time.Second},
	} {
		opts, _, err := parseDesktopUseV2(&visionRuntime{backend: newV2Fixture()}, tc.args)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if opts.timeout != tc.want {
			t.Errorf("%s: timeout %v, want %v", tc.name, opts.timeout, tc.want)
		}
	}
}

func TestDesktopFileVerifyExplainsWhyItFailed(t *testing.T) {
	base := t.TempDir()
	approved := filepath.Join(base, "approved")
	if err := os.Mkdir(approved, 0o700); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(approved, "inside.xlsx")
	outside := filepath.Join(base, "outside.xlsx")
	for _, path := range []string{inside, outside} {
		if err := os.WriteFile(path, []byte("fixture workbook"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manager, err := policy.Open(filepath.Join(base, "config.json"), filepath.Join(base, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if code := checkApprovedFile(manager, fileCondition{path: inside}); code != "FILE_SCOPE_DENIED" {
		t.Fatalf("unrestricted policy: %q", code)
	}
	if err := manager.Set("allowedDirectories", []string{approved}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path     string
		minBytes int64
		want     string
	}{
		{inside, 1, ""},
		{inside, 1024, "FILE_TOO_SMALL"},
		{outside, 1, "FILE_SCOPE_DENIED"},
		{approved, 1, "FILE_NOT_REGULAR"},
		{filepath.Join(approved, "missing.xlsx"), 0, "FILE_NOT_FOUND"},
	} {
		if code := checkApprovedFile(manager, fileCondition{tc.path, tc.minBytes}); code != tc.want {
			t.Errorf("%s min %d: %q, want %q", tc.path, tc.minBytes, code, tc.want)
		}
	}
	if msg := fileVerifyMessage("FILE_SCOPE_DENIED"); msg == fileVerifyMessage("FILE_NOT_FOUND") {
		t.Fatal("scope denial must not read like a missing file")
	}
}
