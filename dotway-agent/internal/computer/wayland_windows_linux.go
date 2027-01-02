//go:build linux && !android

package computer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	atspiStateActive  = 1
	toldWindowsLimit  = 1500 * time.Millisecond
	toldWindowAnswer  = 250 * time.Millisecond
	toldWindowsPerApp = 32
	fileChooserRole   = "file chooser"
)

// DesktopWindows asks the accessibility service. GNOME lets no program list the
// windows of others, so this is only what programs tell about themselves:
// GTK programs, Chrome and the dialogs of the desktop do, Firefox from the snap
// and many others do not. It is good for finding a window that must not get
// input, never for proving that there is none.
func (x11) DesktopWindows(ctx context.Context) (ToldWindows, error) {
	ctx, cancel := context.WithTimeout(ctx, toldWindowsLimit)
	defer cancel()
	conn, err := connectATSPI(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	apps, err := toldChildren(ctx, conn, atspiRef{Bus: atspiRegistryName, Path: atspiRootPath})
	if err != nil {
		return nil, fmt.Errorf("%w: AT-SPI registry is unavailable", ErrUnavailable)
	}
	if len(apps) > atspiMaxApps {
		return nil, fmt.Errorf("%w: AT-SPI application list exceeds the bound", ErrUnavailable)
	}
	var out ToldWindows
	for _, app := range apps {
		windows, err := toldChildren(ctx, conn, app)
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%w: the accessibility service answers too slowly", ErrUnavailable)
		}
		if err != nil || len(windows) == 0 {
			continue // a program without a window, or one that hangs
		}
		pid, err := atspiBusPID(ctx, conn, app.Bus)
		if err != nil {
			continue
		}
		name := toldName(ctx, conn, app)
		process, foreign := processOf(int(pid))
		for _, window := range windows[:min(len(windows), toldWindowsPerApp)] {
			states := toldStates(ctx, conn, window)
			if states&(1<<atspiStateShowing) == 0 || process == "gnome-shell" {
				continue
			}
			role := toldRole(ctx, conn, window)
			out = append(out, ToldWindow{
				App: name, Title: toldName(ctx, conn, window), Process: process, PID: int(pid),
				Active: states&(1<<atspiStateActive) != 0, Guarded: guardedWindow(process, role, foreign),
			})
		}
	}
	return out, nil
}

// guardedWindow names windows that no AI may use. A dialog of the desktop that
// gives permissions must be answered by the person alone.
func guardedWindow(process, role string, foreign bool) string {
	name := strings.ToLower(process)
	switch {
	case foreign:
		return "a program with more rights than Dotway has a window open"
	case strings.HasPrefix(name, "xdg-desktop-portal"):
		if role == fileChooserRole {
			return ""
		}
		return "a permission dialog of the desktop is open"
	case strings.HasPrefix(name, "dotway"):
		return "a window of Dotway itself is open"
	case strings.HasPrefix(name, "gcr-prompter"), strings.HasPrefix(name, "pinentry"), strings.Contains(name, "askpass"),
		strings.HasPrefix(name, "polkit"), strings.Contains(name, "polkit-agent"), name == "gnome-keyring-daemon", name == "seahorse":
		return "a password prompt is open"
	case passwordManager(name):
		return "a password manager is open"
	}
	return ""
}

// processOf gives the name of the program and whether it runs as another user.
func processOf(pid int) (name string, foreign bool) {
	dir := fmt.Sprintf("/proc/%d", pid)
	if info, err := os.Stat(dir); err == nil {
		if owner, ok := info.Sys().(*syscall.Stat_t); ok && int(owner.Uid) != os.Getuid() {
			foreign = true
		}
	}
	if path, err := os.Readlink(dir + "/exe"); err == nil {
		return filepath.Base(strings.TrimSuffix(path, " (deleted)")), foreign
	}
	if raw, err := os.ReadFile(dir + "/comm"); err == nil {
		name = strings.TrimSpace(string(raw))
	}
	return name, foreign
}

func toldCall(ctx context.Context, conn *dbus.Conn, ref atspiRef, method string, args ...any) *dbus.Call {
	ctx, cancel := context.WithTimeout(ctx, toldWindowAnswer)
	defer cancel()
	return conn.Object(ref.Bus, ref.Path).CallWithContext(ctx, method, 0, args...)
}

func toldChildren(ctx context.Context, conn *dbus.Conn, ref atspiRef) ([]atspiRef, error) {
	var raw []struct {
		Bus  string
		Path dbus.ObjectPath
	}
	if err := toldCall(ctx, conn, ref, atspiAccessibleIface+".GetChildren").Store(&raw); err != nil {
		return nil, err
	}
	out := make([]atspiRef, 0, len(raw))
	for _, child := range raw {
		if child.Bus != "" && child.Path != atspiNullPath && child.Path.IsValid() {
			out = append(out, atspiRef{Bus: child.Bus, Path: child.Path})
		}
	}
	return out, nil
}

func toldName(ctx context.Context, conn *dbus.Conn, ref atspiRef) string {
	var value dbus.Variant
	if toldCall(ctx, conn, ref, "org.freedesktop.DBus.Properties.Get", atspiAccessibleIface, "Name").Store(&value) != nil {
		return ""
	}
	name, _ := value.Value().(string)
	if runes := []rune(name); len(runes) > 256 {
		name = string(runes[:256])
	}
	return name
}

func toldRole(ctx context.Context, conn *dbus.Conn, ref atspiRef) string {
	var role string
	_ = toldCall(ctx, conn, ref, atspiAccessibleIface+".GetRoleName").Store(&role)
	return role
}

func toldStates(ctx context.Context, conn *dbus.Conn, ref atspiRef) uint64 {
	var raw []uint32
	if toldCall(ctx, conn, ref, atspiAccessibleIface+".GetState").Store(&raw) != nil || len(raw) == 0 {
		return 0
	}
	states := uint64(raw[0])
	if len(raw) > 1 {
		states |= uint64(raw[1]) << 32
	}
	return states
}
