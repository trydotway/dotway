package browser

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Opening a real page would take over the screen, so this hands Windows a
// script without a window instead.
func TestShellOpen(t *testing.T) {
	if _, err := exec.LookPath("wscript.exe"); err != nil {
		t.Skip("Windows Script Host is missing")
	}
	dir := t.TempDir()
	marker, script := filepath.Join(dir, "opened"), filepath.Join(dir, "open me.vbs")
	source := `CreateObject("Scripting.FileSystemObject").CreateTextFile("` + marker + `").Close`
	if err := os.WriteFile(script, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := shellOpen(script); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Windows did not open the file")
		}
	}
	if err := shellOpen(filepath.Join(dir, "missing.vbs")); err == nil {
		t.Fatal("a missing file was reported as opened")
	}
}

func TestInstalledBrowserIsFound(t *testing.T) {
	if path := appPath("msedge.exe"); path == "" {
		t.Skip("Edge is not installed")
	} else if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if path := appPath("no-such-browser.exe"); path != "" {
		t.Fatal(path)
	}
}
