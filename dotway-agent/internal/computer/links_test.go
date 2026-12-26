package computer

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestNormalizeLink(t *testing.T) {
	for raw, want := range map[string]string{
		"https://example.com":                              "https://example.com",
		"HTTPS://Example.com/A?b=1&c=2#d":                  "https://Example.com/A?b=1&c=2#d",
		"http://localhost:8080/x":                          "http://localhost:8080/x",
		"http://[::1]:8080/x":                              "http://[::1]:8080/x",
		"https://example.com/a b?q=a b&r=%20%26":           "https://example.com/a%20b?q=a%20b&r=%20%26",
		`https://example.com/?q="x"&calc.exe`:              "https://example.com/?q=%22x%22&calc.exe",
		"https://example.com/?q='x'`id`$(id)":              "https://example.com/?q=%27x%27%60id%60$(id)",
		`https://example.com/?p=C:\Users`:                  "https://example.com/?p=C:%5CUsers",
		"https://example.com/?a=%PATH%25":                  "https://example.com/?a=%PATH%25",
		"https://vi.wikipedia.org/wiki/Việt_Nam?x=Đà Nẵng": "https://vi.wikipedia.org/wiki/Vi%E1%BB%87t_Nam?x=%C4%90%C3%A0%20N%E1%BA%B5ng",
		"https://example.com/|^{}<>":                       "https://example.com/%7C%5E%7B%7D%3C%3E",
	} {
		got, err := NormalizeLink(raw)
		if err != nil || got != want {
			t.Errorf("%q = %q, %v, want %q", raw, got, err, want)
			continue
		}
		if strings.ContainsAny(got, " \"'`<>\\^{|}\t\r\n") {
			t.Errorf("%q left a dangerous character in %q", raw, got)
		}
		if again, err := NormalizeLink(got); err != nil || again != got {
			t.Errorf("%q is not stable: %q, %v", got, again, err)
		}
		if _, err := url.Parse(got); err != nil {
			t.Errorf("%q does not parse: %v", got, err)
		}
	}
}

func TestNormalizeLinkRefuses(t *testing.T) {
	for name, raw := range map[string]string{
		"empty": "", "too long": "https://example.com/" + strings.Repeat("a", MaxLinkBytes), "too long once encoded": "https://example.com/" + strings.Repeat("ệ", 600),
		"file": "file:///etc/passwd", "javascript": "javascript:alert(1)", "data": "data:text/html,x", "ms-settings": "ms-settings:privacy",
		"custom scheme": "vscode://file/x", "view-source": "view-source:https://example.com", "no scheme": "example.com", "relative scheme": "//example.com",
		"no host": "https:///path", "opaque": "https:example.com", "only a port": "https://:443/", "UNC": `\\host\share`,
		"user": "https://user@example.com", "password": "https://user:secret@example.com", "empty user": "https://@example.com",
		"backslash host": `https://example.com\@evil.test/`, "backslash path": `https://example.com\..\x`,
		"newline": "https://example.com/\nHost: x", "tab": "https://exa\tmple.com", "nul": "https://example.com/\x00", "delete": "https://example.com/\x7f",
		"invalid UTF-8": "https://example.com/\xff", "unicode host": "https://exаmple.com", "quoted host": `https://exa"mple.com`,
		"leading space": " https://example.com", "option": "--gpu-launcher=calc", "encoded host": "https://ex%61mple.com",
	} {
		if got, err := NormalizeLink(raw); !errors.Is(err, ErrLinkRefused) {
			t.Errorf("%s: %q was accepted as %q (%v)", name, raw, got, err)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: the error repeats the link", name)
		}
	}
}

func linkFixture(t *testing.T) (linuxDesktopConfig, string, func(name, content string)) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no executable files in the sense of a Linux application entry")
	}
	root := t.TempDir()
	write := func(name, content string) {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("bin/browser", "")
	entry := func(exec string) string {
		return "[Desktop Entry]\nType=Application\nName=Browser\nExec=" + exec + "\n"
	}
	write("applications/browser.desktop", entry("browser --new-window %U"))
	write("applications/nolink.desktop", entry("browser"))
	write("applications/quoted.desktop", entry(`sh -c "browser %u"`))
	cfg := linuxDesktopConfig{Dirs: []string{filepath.Join(root, "applications")}, SearchPath: []string{filepath.Join(root, "bin")}}
	return cfg, root, write
}

func TestLinuxLinkHandler(t *testing.T) {
	cfg, root, write := linkFixture(t)
	write("user.list", "[Added Associations]\nx-scheme-handler/https=nolink.desktop\n[Default Applications]\nx-scheme-handler/https=removed.desktop;browser.desktop;\n")
	write("system.list", "[Default Applications]\nx-scheme-handler/https=nolink.desktop\nx-scheme-handler/http=nolink.desktop\n")
	write("shell.list", "[Default Applications]\nx-scheme-handler/https=quoted.desktop\n")
	lists := []string{filepath.Join(root, "missing.list"), filepath.Join(root, "user.list"), filepath.Join(root, "system.list")}
	browser, err := resolveLinuxLinkHandler(t.Context(), "https", cfg, lists)
	want, _ := filepath.EvalSymlinks(filepath.Join(root, "bin", "browser"))
	if err != nil || browser.Path != want || !slices.Equal(browser.Args, []string{"--new-window"}) || browser.Identity == "" {
		t.Fatalf("browser = %+v, %v", browser, err)
	}
	if _, err := resolveLinuxLinkHandler(t.Context(), "http", cfg, lists); !errors.Is(err, ErrAppUnverifiable) {
		t.Errorf("an entry that takes no link: %v", err)
	}
	if _, err := resolveLinuxLinkHandler(t.Context(), "https", cfg, []string{filepath.Join(root, "shell.list")}); !errors.Is(err, ErrAppUnverifiable) {
		t.Errorf("an entry that uses a shell: %v", err)
	}
	if _, err := resolveLinuxLinkHandler(t.Context(), "https", cfg, nil); !errors.Is(err, ErrAppNotFound) {
		t.Errorf("no default browser: %v", err)
	}
}

func TestLinkLaunchNeedsAnApprovedBrowser(t *testing.T) {
	cfg, root, write := linkFixture(t)
	write("user.list", "[Default Applications]\nx-scheme-handler/https=browser.desktop\n")
	browser, err := resolveLinuxLinkHandler(t.Context(), "https", cfg, []string{filepath.Join(root, "user.list")})
	if err != nil {
		t.Fatal(err)
	}
	browser.Args = append(browser.Args, "https://example.com/?a=1&b=2")
	var started [][]string
	start := func(_ context.Context, path string, args []string) error {
		started = append(started, append([]string{path}, args...))
		return nil
	}
	if _, err := launchApprovedApp(t.Context(), browser, func(string) bool { return false }, start); !errors.Is(err, ErrScopeDenied) || started != nil {
		t.Fatalf("a browser outside the scope was started: %v, %v", started, err)
	}
	id, err := launchApprovedApp(t.Context(), browser, func(id string) bool { return id == browser.Identity }, start)
	if err != nil || id != browser.Identity || len(started) != 1 || !slices.Equal(started[0][1:], []string{"--new-window", "https://example.com/?a=1&b=2"}) {
		t.Fatalf("started %q, %q, %v", started, id, err)
	}
}
