package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dotway.dev/agent/internal/policy"
)

func TestSearchConfinement(t *testing.T) {
	ctx := context.Background()
	allowed, outside := t.TempDir(), t.TempDir()
	for _, item := range []struct{ dir, data string }{{allowed, "needle visible"}, {outside, "needle private"}} {
		if err := os.WriteFile(filepath.Join(item.dir, "sample.txt"), []byte(item.data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(allowed, "outside")
	linkErr := os.Symlink(outside, link)
	m, err := policy.Global()
	if err != nil {
		t.Fatal(err)
	}
	original := m.Config().AllowedDirectories
	t.Cleanup(func() {
		if err := m.Set("allowedDirectories", original); err != nil {
			t.Error(err)
		}
	})
	if err := m.Set("allowedDirectories", []string{allowed}); err != nil {
		t.Fatal(err)
	}
	for _, denied := range []string{outside, link} {
		if denied == link && linkErr != nil {
			t.Logf("symlink fixture unavailable: %v", linkErr)
			continue
		}
		if _, err := startSearch(ctx, map[string]any{"path": denied, "pattern": "needle", "searchType": "content"}); err == nil {
			t.Fatalf("accepted disallowed search path %q", denied)
		}
	}
	result, err := startSearch(ctx, map[string]any{"path": allowed, "pattern": "needle", "searchType": "content"})
	if err != nil {
		t.Fatal(err)
	}
	s := finishSearch(t, searchID(t, result))
	status, results, errText := s.snapshot()
	if s.Backend != "go-fallback" || status != "COMPLETED" || len(results) != 1 || !strings.Contains(results[0], "needle visible") {
		t.Fatalf("backend=%s status=%s results=%v error=%q", s.Backend, status, results, errText)
	}
}
