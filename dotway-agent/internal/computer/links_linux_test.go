//go:build linux && !android

package computer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The browser is a script that records its arguments, one per line.
func TestLinuxOpenLinkPassesOneArgument(t *testing.T) {
	_, root, write := linkFixture(t)
	out := filepath.Join(root, "argv")
	program := filepath.Join(root, "bin", "browser")
	write("bin/browser", "#!/bin/sh\nprintf '%s\\n' \"$@\" > \""+out+".tmp\" && mv \""+out+".tmp\" \""+out+"\"\n")
	write("applications/browser.desktop", "[Desktop Entry]\nType=Application\nName=Browser\nExec="+program+" --new-window %U\n")
	write("config/mimeapps.list", "[Default Applications]\nx-scheme-handler/https=browser.desktop\n")
	t.Setenv("XDG_DATA_HOME", root)
	t.Setenv("XDG_DATA_DIRS", filepath.Join(root, "none"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CONFIG_DIRS", filepath.Join(root, "none"))
	const link = "https://example.com/a b?q=\"x\"&r=$(touch pwned);`id`&s='y'"
	if _, err := (x11{}).OpenLink(t.Context(), link, func(string) bool { return false }); !errors.Is(err, ErrScopeDenied) {
		t.Fatalf("unapproved browser: %v", err)
	}
	if _, err := (x11{}).OpenLink(t.Context(), "file:///etc/passwd", nil); !errors.Is(err, ErrLinkRefused) {
		t.Fatalf("file link: %v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a refused link started the browser")
	}
	id, err := (x11{}).OpenLink(t.Context(), link, func(string) bool { return true })
	if err != nil || id == "" {
		t.Fatal(id, err)
	}
	var got []byte
	for range 200 {
		if got, err = os.ReadFile(out); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	want := "--new-window\nhttps://example.com/a%20b?q=%22x%22&r=$(touch%20pwned);%60id%60&s=%27y%27\n"
	if string(got) != want {
		t.Fatalf("browser arguments %q, want %q", got, want)
	}
}
