//go:build windows

package policy

import (
	"path/filepath"
	"testing"
)

func TestWindowsPathNamespaces(t *testing.T) {
	for _, path := range []string{`\\?\C:\temp\file`, `//?/C:/temp/file`, `\\.\NUL`, `C:relative`, `C:\temp\file:stream`, `C:\temp\NUL.txt`, `C:\temp\COM1`, `C:/temp/LPT¹.txt`, `//./NUL`, `C:\temp\ambiguous. `} {
		if _, err := canonicalForPolicy(path); err == nil {
			t.Errorf("accepted ambiguous device path %q", path)
		}
	}
	root := t.TempDir()
	if _, err := canonicalForPolicy(filepath.Join(root, "normal.txt")); err != nil {
		t.Fatal(err)
	}
}
