// Package browser shows a page on the screen of this computer. On Linux it
// does not depend on xdg-open alone: that is missing on small systems, does
// nothing without a default browser, and can end up in a text browser.
package browser

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var (
	// ErrNoScreen means a server or an SSH session: the page has to be opened
	// on another device.
	ErrNoScreen = errors.New("this session has no screen")
	// ErrNoBrowser means there is a screen, but nothing on it shows web pages.
	ErrNoBrowser = errors.New("no web browser was found")
)

// startGrace is how long a browser has to report that it cannot start.
const startGrace = 3 * time.Second

// HasScreen is false for SSH sessions and for Linux without a display.
func HasScreen(goos string, getenv func(string) string) bool {
	ssh := getenv("SSH_CONNECTION") != "" || getenv("SSH_TTY") != ""
	if goos != "linux" {
		return !ssh
	}
	if getenv("WAYLAND_DISPLAY") != "" {
		return true
	}
	// "localhost:10.0" is a window forwarded over SSH, ":1" is a real desktop,
	// for example VNC started from an SSH session.
	host, _, found := strings.Cut(getenv("DISPLAY"), ":")
	return found && (host == "" || host == "unix" || !ssh)
}

// Dir is where Install keeps a browser: <Dotway home>/browser.
func Dir(dotwayHome string) string { return filepath.Join(dotwayHome, "browser") }

// Installed returns the browser Install put into dir, or "".
func Installed(dir string) string {
	path := filepath.Join(dir, "firefox", "firefox")
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode()&0o100 != 0 {
		return path
	}
	return ""
}

// Open shows link, a web address the caller has checked. dir may hold a
// browser from Install.
func Open(link, dir string) error {
	if remote := editorBrowser(os.Getenv); remote != "" && start(remote, link) == nil {
		return nil
	}
	if !HasScreen(runtime.GOOS, os.Getenv) && !windowsSubsystem() {
		return ErrNoScreen
	}
	return open(link, dir)
}

// editorBrowser is the helper that VS Code and its relatives set in BROWSER.
// It opens the page on the computer in front of the person, also over SSH.
func editorBrowser(getenv func(string) string) string {
	path := getenv("BROWSER")
	if filepath.IsAbs(path) && strings.HasSuffix(filepath.ToSlash(path), "/helpers/browser.sh") {
		return path
	}
	return ""
}
