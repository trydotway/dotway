package browser

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// graphical lists browsers by command name, the usual ones first.
var graphical = []string{
	"firefox", "firefox-esr", "google-chrome", "google-chrome-stable", "chromium", "chromium-browser",
	"microsoft-edge", "microsoft-edge-stable", "brave-browser", "brave", "vivaldi", "vivaldi-stable", "opera",
	"librewolf", "waterfox", "zen-browser", "epiphany-browser", "epiphany", "falkon", "konqueror",
	// Flatpak exports these commands, usually outside PATH.
	"org.mozilla.firefox", "com.google.Chrome", "org.chromium.Chromium", "com.brave.Browser", "com.microsoft.Edge",
	"io.gitlab.librewolf-community", "app.zen_browser.zen", "org.gnome.Epiphany",
}

func extraDirs() []string {
	dirs := []string{"/snap/bin", "/var/lib/flatpak/exports/bin"}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local/share/flatpak/exports/bin"), filepath.Join(home, ".local/bin"))
	}
	return dirs
}

func open(link, dir string) error {
	if windowsSubsystem() {
		for _, name := range []string{"wslview", "rundll32.exe", "/mnt/c/Windows/System32/rundll32.exe"} {
			path, err := exec.LookPath(name)
			if err != nil {
				continue
			}
			args := []string{link}
			if name != "wslview" {
				args = []string{"url.dll,FileProtocolHandler", link}
			}
			if start(path, args...) == nil {
				return nil
			}
		}
	}
	if defaultBrowser() {
		if path, err := exec.LookPath("xdg-open"); err == nil && start(path, link) == nil {
			return nil
		}
	}
	for _, name := range graphical {
		if path := find(name); path != "" && start(path, link) == nil {
			return nil
		}
	}
	if path := Installed(dir); path != "" && start(path, link) == nil {
		return nil
	}
	return ErrNoBrowser
}

func find(name string) string {
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	for _, dir := range extraDirs() {
		if path, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return path
		}
	}
	return ""
}

// defaultBrowser asks the desktop for its browser. Without one, xdg-open
// guesses, and can start a text browser nobody sees.
func defaultBrowser() bool {
	ctx, cancel := context.WithTimeout(context.Background(), startGrace)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "xdg-mime", "query", "default", "x-scheme-handler/https").Output()
	name, isDesktopFile := strings.CutSuffix(strings.TrimSpace(string(raw)), ".desktop")
	return err == nil && isDesktopFile && !slices.Contains([]string{"w3m", "lynx", "links", "links2", "elinks"}, name)
}

// windowsSubsystem is true in WSL, where Windows shows the page.
func windowsSubsystem() bool {
	if os.Getenv("WSL_DISTRO_NAME") == "" || os.Getenv("SSH_CONNECTION") != "" {
		return false
	}
	raw, err := os.ReadFile("/proc/sys/kernel/osrelease")
	return err == nil && strings.Contains(strings.ToLower(string(raw)), "microsoft")
}

// start runs a browser in a session of its own, so closing the terminal does
// not close it. A program that fails at once counts as not started.
func start(path string, args ...string) error {
	command := exec.Command(path, args...)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(startGrace):
		return nil
	}
}

func executable(name string) error {
	if _, err := exec.LookPath(name); err != nil {
		return errors.New(name + " is needed to unpack a browser")
	}
	return nil
}
