package policy

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPosixSymlinkParentResolution(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX path traversal semantics")
	}
	dir := t.TempDir()
	allowed, outside := filepath.Join(dir, "allowed"), filepath.Join(dir, "outside")
	inTree := filepath.Join(allowed, "nested", "child")
	outTree := filepath.Join(outside, "child")
	for _, path := range []string{inTree, outTree} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, root := range []string{allowed, outside} {
		if err := os.WriteFile(filepath.Join(root, "report.txt"), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	links := map[string]string{"inside": inTree, "outside": outTree}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(allowed, name)); err != nil {
			t.Fatal(err)
		}
	}

	manager := testManager(t)
	if err := manager.Set("allowedDirectories", []string{allowed}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"outside/../report.txt", "outside/../new/target.txt", "missing/../report.txt"} {
		// Keep the parent component in the requested path.
		if err := manager.CheckPath(allowed + "/" + path); err == nil {
			t.Errorf("accepted %q after discarding its parent traversal", path)
		}
	}
	relativePath := allowed + "/inside/../new/target.txt"
	resolved, err := manager.ResolvePath(relativePath)
	if err != nil {
		t.Fatal(err)
	}
	canonicalAllowed, err := filepath.EvalSymlinks(allowed)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(canonicalAllowed, "nested", "new", "target.txt")
	if resolved != want {
		t.Fatalf("resolved %q; want %q", resolved, want)
	}
	if err := manager.Set("allowedDirectories", []string{allowed + "/outside/.."}); err == nil {
		t.Fatal("ambiguous configured directory changed the grant")
	}
	if err := manager.CheckPath(filepath.Join(outside, "report.txt")); err == nil {
		t.Fatal("ambiguous update authorized an unrelated directory")
	}
	if err := manager.CheckPath(filepath.Join(allowed, "report.txt")); err != nil {
		t.Fatalf("ambiguous update removed the original grant: %v", err)
	}
}
