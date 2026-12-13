package policy

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestAllowedRootReplacementDoesNotInheritGrant(t *testing.T) {
	m := testManager(t)
	dir := t.TempDir()
	allowed := filepath.Join(dir, "allowed")
	if err := os.Mkdir(allowed, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := m.Set("allowedDirectories", []string{allowed}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(allowed, filepath.Join(dir, "old")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("OS prevents replacement of the pinned root: %v", err)
		}
		t.Fatal(err)
	}
	if err := os.Mkdir(allowed, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(allowed, "new.txt")
	if err := m.CheckPath(path); err == nil {
		t.Fatal("replacement directory inherited the grant")
	}
	if err := m.Set("fileReadLineLimit", 32); err != nil {
		t.Fatal(err)
	}
	if err := m.CheckPath(path); err == nil {
		t.Fatal("unrelated config update reopened a changed directory")
	}
	if err := m.Set("allowedDirectories", []string{allowed}); err != nil {
		t.Fatal(err)
	}
	if err := m.CheckPath(path); err != nil {
		t.Fatalf("explicitly configured replacement is inaccessible: %v", err)
	}
}

func TestAllowedRootSymlinkAliasAndFailedUpdate(t *testing.T) {
	m := testManager(t)
	allowed, other := t.TempDir(), t.TempDir()
	linkDir := t.TempDir()
	alias := filepath.Join(linkDir, "alias")
	if err := os.Symlink(allowed, alias); err != nil {
		t.Skipf("OS cannot create symlink fixture: %v", err)
	}
	if err := m.Set("allowedDirectories", []string{alias}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(allowed, "new.txt")
	resolved, err := m.ResolvePath(filepath.Join(alias, "new.txt"))
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := canonicalForPolicy(path)
	if err != nil || resolved != canonical {
		t.Fatalf("resolved %q, want %q, err=%v", resolved, canonical, err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, alias); err != nil {
		t.Fatal(err)
	}
	if err := m.Set("allowedDirectories", []string{filepath.Join(linkDir, "missing")}); err == nil {
		t.Fatal("missing directory accepted")
	}
	if err := m.Set("fileReadLineLimit", 32); err != nil {
		t.Fatal(err)
	}
	if err := m.CheckPath(path); err != nil {
		t.Fatalf("failed update lost the original grant: %v", err)
	}
	if err := m.CheckPath(filepath.Join(alias, "new.txt")); err == nil {
		t.Fatal("changed symlink retargeted the grant")
	}
}

func TestPinnedPathRejectsSymlinkReplacement(t *testing.T) {
	m := testManager(t)
	allowed, outside := t.TempDir(), t.TempDir()
	subdir := filepath.Join(allowed, "subdir")
	if err := os.Mkdir(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := "sample.txt"
	outsideFile := filepath.Join(outside, file)
	want := "private sentinel"
	if err := os.WriteFile(outsideFile, []byte(want), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Set("allowedDirectories", []string{allowed}); err != nil {
		t.Fatal(err)
	}
	root, rel, err := m.OpenPath(filepath.Join(subdir, file))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.Rename(subdir, subdir+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, subdir); err != nil {
		t.Skipf("OS cannot create symlink fixture: %v", err)
	}
	if f, err := root.Open(rel); err == nil {
		f.Close()
		t.Error("pinned read followed a directory outside the grant")
	}
	if f, err := root.OpenFile(rel, os.O_WRONLY|os.O_TRUNC, 0); err == nil {
		f.Close()
		t.Error("pinned write followed a directory outside the grant")
	}
	if got, err := os.ReadFile(outsideFile); err != nil || string(got) != want {
		t.Fatalf("outside fixture changed: %q, %v", got, err)
	}
}
