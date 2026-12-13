//go:build unix

package policy

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// T069-05: a name swapped for a FIFO between inspection and open is refused
// without blocking; the same holds for a FIFO at the configuration path.

func expectPromptly(t *testing.T, fifo string, read func() error, check func(error) bool) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- read() }()
	select {
	case err := <-done:
		if !check(err) {
			t.Fatalf("unexpected result: %v", err)
		}
	case <-time.After(5 * time.Second):
		// Release the stuck reader so the test binary can exit.
		if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
		<-done
		t.Fatal("opening a FIFO blocked before the handle check")
	}
}

func TestVerifiedOpenRefusesSwapToFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.last-good.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	verifiedOpenHook = func(p string) {
		_ = os.Remove(p)
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			panic(err)
		}
	}
	defer func() { verifiedOpenHook = nil }()
	expectPromptly(t, path, func() error { _, err := readVerifiedRegular(path, 1024); return err },
		func(err error) bool { return errors.Is(err, errChangedDuringOpen) })
}

func TestConfigReadRefusesFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	expectPromptly(t, path, func() error { _, err := readConfigBytes(path); return err },
		func(err error) bool { return err != nil })
	if rep := InspectConfigFile(path); rep.State == "valid" || rep.State == "attention" {
		t.Fatalf("a FIFO configuration was reported as loadable: %+v", rep)
	}
}
