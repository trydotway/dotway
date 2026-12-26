package browser

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const page = "https://trydotway.com/portal/verify?user_code=JA3J-U2UZ&x=1"

// desktop gives the test a screen and a PATH with only the given programs.
func desktop(t *testing.T, programs map[string]string) (opened func() string) {
	t.Helper()
	bin, home := t.TempDir(), t.TempDir()
	log := filepath.Join(home, "opened")
	for name, script := range programs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nLOG="+log+"\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for key, value := range map[string]string{"PATH": bin, "HOME": home, "DISPLAY": ":99", "WAYLAND_DISPLAY": "", "BROWSER": "", "WSL_DISTRO_NAME": "", "SSH_CONNECTION": "", "SSH_TTY": ""} {
		t.Setenv(key, value)
	}
	return func() string {
		raw, _ := os.ReadFile(log)
		return strings.TrimSpace(string(raw))
	}
}

const records = `echo "${0##*/} $1" >> $LOG`

func TestOpenPicksAWorkingBrowser(t *testing.T) {
	if _, err := os.Stat("/snap/bin/firefox"); err == nil {
		t.Skip("this computer has a browser outside PATH")
	}
	for name, tc := range map[string]struct {
		programs map[string]string
		want     string
	}{
		"default browser":     {map[string]string{"xdg-mime": "echo firefox.desktop", "xdg-open": records, "chromium": records}, "xdg-open " + page},
		"no xdg-open":         {map[string]string{"chromium": records}, "chromium " + page},
		"no default browser":  {map[string]string{"xdg-mime": "", "xdg-open": records, "firefox-esr": records}, "firefox-esr " + page},
		"text browser only":   {map[string]string{"xdg-mime": "echo w3m.desktop", "xdg-open": records}, ""},
		"xdg-open fails":      {map[string]string{"xdg-mime": "echo gone.desktop", "xdg-open": "exit 3", "firefox": records}, "firefox " + page},
		"first browser fails": {map[string]string{"firefox": "exit 1", "google-chrome": records}, "google-chrome " + page},
		"nothing":             {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			opened := desktop(t, tc.programs)
			err := Open(page, t.TempDir())
			if (tc.want == "") != errors.Is(err, ErrNoBrowser) || (err == nil) != (tc.want != "") {
				t.Fatalf("error %v", err)
			}
			if got := opened(); got != tc.want {
				t.Fatalf("opened %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOpenWithoutAScreen(t *testing.T) {
	opened := desktop(t, map[string]string{"firefox": records})
	t.Setenv("DISPLAY", "")
	if err := Open(page, ""); !errors.Is(err, ErrNoScreen) || opened() != "" {
		t.Fatalf("%v, opened %q", err, opened())
	}
}

// A browser that keeps running must not hold up the command.
func TestOpenDoesNotWaitForTheBrowser(t *testing.T) {
	desktop(t, map[string]string{"firefox": "exec /bin/sleep 20"})
	started := time.Now()
	if err := Open(page, ""); err != nil || time.Since(started) > startGrace+2*time.Second {
		t.Fatalf("%v after %s", err, time.Since(started))
	}
}

func TestInstall(t *testing.T) {
	for _, tool := range []string{"tar", "xz"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is missing")
		}
	}
	source := t.TempDir()
	if err := os.MkdirAll(filepath.Join(source, "firefox"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "firefox", "firefox"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(source, "a.tar.xz")
	if raw, err := exec.Command("tar", "-cJf", archive, "-C", source, "firefox").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, raw)
	}
	body, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	platform := map[string]string{"amd64": "linux-x86_64", "arm64": "linux-aarch64"}[runtime.GOARCH]
	name := platform + "/en-US/firefox-162.0.2.tar.xz"
	sum := sha256.Sum256(body)
	sums := hex.EncodeToString(sum[:]) + "  " + name + "\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/versions":
			_, _ = w.Write([]byte(`{"LATEST_FIREFOX_VERSION":"162.0.2"}`))
		case "/162.0.2/SHA256SUMS":
			_, _ = w.Write([]byte(sums))
		case "/162.0.2/" + name:
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer func(versions, releases string) { versionsURL, releasesURL = versions, releases }(versionsURL, releasesURL)
	versionsURL, releasesURL = server.URL+"/versions", server.URL+"/"

	dir, last := t.TempDir(), 0
	if err = Install(t.Context(), dir, func(percent int) { last = percent }); err != nil || Installed(dir) == "" || last != 100 {
		t.Fatalf("%v, installed %q, %d%%", err, Installed(dir), last)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("left behind: %v", entries)
	}

	sums = strings.Repeat("0", 64) + "  " + name + "\n"
	other := t.TempDir()
	if err = Install(t.Context(), other, nil); err == nil || Installed(other) != "" {
		t.Fatalf("a changed archive was accepted: %v", err)
	}
	if entries, _ := os.ReadDir(other); len(entries) != 0 {
		t.Fatalf("left behind: %v", entries)
	}
}
