package tools

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"dotway.dev/agent/internal/policy"
)

func setFilesystemTestRoots(t *testing.T, roots ...string) {
	t.Helper()
	manager, err := policy.Global()
	if err != nil {
		t.Fatal(err)
	}
	previous := manager.Config().AllowedDirectories
	t.Cleanup(func() {
		if err := manager.Set("allowedDirectories", previous); err != nil {
			t.Error(err)
		}
	})
	if err := manager.Set("allowedDirectories", roots); err != nil {
		t.Fatal(err)
	}
}

func TestFilesystemToolsRespectAllowedRoot(t *testing.T) {
	sandbox := t.TempDir()
	allowed, sibling := filepath.Join(sandbox, "allowed"), filepath.Join(sandbox, "allowed-extra")
	for _, directory := range []string{allowed, sibling} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	setFilesystemTestRoots(t, allowed)

	ctx := t.Context()
	path := filepath.Join(allowed, "source.txt")
	outside := filepath.Join(sibling, "sentinel.txt")
	if err := os.WriteFile(outside, []byte("outside-marker"), 0o600); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(allowed, "new", "nested")
	if _, err := createDirectory(ctx, map[string]any{"path": nested}); err != nil {
		t.Fatal(err)
	}
	if _, err := writeFile(ctx, map[string]any{"path": path, "content": "inside-marker"}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		from string
		to   string
	}{
		{"outside destination", path, outside},
		{"outside source", outside, filepath.Join(nested, "denied.txt")},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := moveFile(ctx, map[string]any{"source": test.from, "destination": test.to}); err == nil {
				t.Fatal("move accepted an operand outside the allowlist")
			}
		})
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "outside-marker" {
		t.Fatalf("outside fixture changed: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(nested, "denied.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("denied move created a destination: %v", err)
	}

	to := filepath.Join(nested, "moved.txt")
	if _, err := moveFile(ctx, map[string]any{"source": path, "destination": to}); err != nil {
		t.Fatal(err)
	}
	if _, err := getFileInfo(ctx, map[string]any{"path": to}); err != nil {
		t.Fatal(err)
	}
	result, err := readMultipleFiles(ctx, map[string]any{"paths": []string{to, outside}})
	content := extractText(result)
	if err != nil || !strings.Contains(content, "inside-marker") || !strings.Contains(content, "access denied") ||
		strings.Contains(content, "outside-marker") {
		t.Fatalf("mixed read result: %q, %v", content, err)
	}
}

func TestFilesystemMoveBetweenAllowedRoots(t *testing.T) {
	fromRoot, toRoot := t.TempDir(), t.TempDir()
	setFilesystemTestRoots(t, fromRoot, toRoot)
	source, destination := filepath.Join(fromRoot, "source.txt"), filepath.Join(toRoot, "destination.txt")
	if err := os.WriteFile(source, []byte("move-fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := moveFile(t.Context(), map[string]any{"source": source, "destination": destination})
	if runtime.GOOS == "windows" {
		if err == nil || !strings.Contains(err.Error(), "cross-root Windows move") {
			t.Fatalf("expected fail-closed Windows cross-root behavior: %v", err)
		}
		if got, readErr := os.ReadFile(source); readErr != nil || string(got) != "move-fixture" {
			t.Fatalf("source changed after denied move: %q, %v", got, readErr)
		}
		if _, statErr := os.Stat(destination); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("denied move created a destination: %v", statErr)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(destination); err != nil || string(got) != "move-fixture" {
		t.Fatalf("destination: %q, %v", got, err)
	}
	if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source still exists after move: %v", err)
	}
}
