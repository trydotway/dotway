package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWebSandbox(t *testing.T) {
	before := bubblewrap
	t.Cleanup(func() { bubblewrap = before })
	for name, tc := range map[string]struct {
		script string
		want   error
	}{
		"works":           {"exit 0", nil},
		"refused":         {"echo 'bwrap: setting up uid map: Permission denied' >&2; exit 1", errWebSandbox},
		"no namespaces":   {"echo 'bwrap: No permissions to create new user namespace' >&2; exit 1", errWebSandbox},
		"another problem": {"echo 'bwrap: Unknown option' >&2; exit 1", nil},
	} {
		bubblewrap = filepath.Join(t.TempDir(), "bwrap")
		if err := os.WriteFile(bubblewrap, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := webSandbox(t.Context()); !errors.Is(err, tc.want) || (err == nil) != (tc.want == nil) {
			t.Errorf("%s: %v", name, err)
		}
	}
	bubblewrap = filepath.Join(t.TempDir(), "missing")
	if err := webSandbox(t.Context()); err != nil {
		t.Fatal(err)
	}
}
