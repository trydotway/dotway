package service

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// macOS shows a notice for a registration file that was written again. One that
// says the same keeps its file, down to the time of the last change.
func TestTheSameRegistrationKeepsItsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agents", "dev.dotway.agent.plist")
	if changed, err := writeIfChanged(path, []byte("one"), 0o600); err != nil || !changed {
		t.Fatal(changed, err)
	}
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("no Unix file modes")
	}
	if changed, err := writeIfChanged(path, []byte("one"), 0o600); err != nil || changed {
		t.Fatal(changed, err)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) || !after.ModTime().Equal(past) {
		t.Fatal("the file was written again", err)
	}
	for name, prepare := range map[string]func() error{
		"another text":    func() error { return os.WriteFile(path, []byte("two"), 0o600) },
		"another mode":    func() error { return os.Chmod(path, 0o644) },
		"no file at all":  func() error { return os.Remove(path) },
		"a symbolic link": func() error { os.Remove(path); return os.Symlink("elsewhere", path) },
	} {
		if err := prepare(); err != nil {
			t.Fatal(name, err)
		}
		if changed, err := writeIfChanged(path, []byte("one"), 0o600); err != nil || !changed {
			t.Fatal(name, changed, err)
		}
		info, err := os.Lstat(path)
		if raw, readErr := os.ReadFile(path); err != nil || readErr != nil || string(raw) != "one" || info.Mode() != 0o600 {
			t.Fatal(name, string(raw), info, err, readErr)
		}
	}
}
