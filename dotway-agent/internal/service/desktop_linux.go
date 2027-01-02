//go:build linux

package service

import (
	"context"
	"errors"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

// systemd starts the user's services as soon as the user signs in. GNOME and
// the other desktops tell systemd a few seconds later where their display is,
// and a service that already runs never hears of it: it would work all day
// without a screen. The same happens after signing out and in again. So the
// background Agent watches for that and starts itself again with the new
// values. A server without a desktop loses no time.

// desktopNames are what a desktop hands to programs. The rest of the
// environment stays as it is.
var desktopNames = []string{"DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY", "XDG_SESSION_TYPE", "XDG_CURRENT_DESKTOP",
	"XDG_SESSION_DESKTOP", "DESKTOP_SESSION", "XDG_DATA_DIRS", "XDG_CONFIG_DIRS"}

var (
	desktopPoll      = 10 * time.Second
	desktopStartPoll = 500 * time.Millisecond
	desktopStartWait = 20 * time.Second // a session is there, its display not yet

	managerEnvironment = readManagerEnvironment
	graphicalSession   = userGraphicalSession
	execAgain          = syscall.Exec
)

// userBus never starts a bus, as a library would do where there is none.
func userBus() (string, error) {
	if address := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); address != "" {
		return address, nil
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		if _, err := os.Stat(filepath.Join(dir, "bus")); err == nil {
			return "unix:path=" + filepath.Join(dir, "bus"), nil
		}
	}
	return "", errors.New("this user has no session bus")
}

// readManagerEnvironment asks the systemd of this user.
func readManagerEnvironment(ctx context.Context) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	address, err := userBus()
	if err != nil {
		return nil, err
	}
	conn, err := dbus.Connect(address, dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var value dbus.Variant
	if err := conn.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1").
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", dbus.FlagNoAutoStart, "org.freedesktop.systemd1.Manager", "Environment").Store(&value); err != nil {
		return nil, err
	}
	list, _ := value.Value().([]string)
	out := map[string]string{}
	for _, entry := range list {
		if name, value, ok := strings.Cut(entry, "="); ok && slices.Contains(desktopNames, name) {
			out[name] = value
		}
	}
	return out, nil
}

// userGraphicalSession reports a local graphical session of this user.
func userGraphicalSession(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return false
	}
	defer conn.Close()
	var sessions []struct {
		ID   string
		UID  uint32
		User string
		Seat string
		Path dbus.ObjectPath
	}
	if err := conn.Object("org.freedesktop.login1", "/org/freedesktop/login1").
		CallWithContext(ctx, "org.freedesktop.login1.Manager.ListSessions", 0).Store(&sessions); err != nil {
		return false
	}
	for _, s := range sessions {
		if int(s.UID) != os.Getuid() || s.Seat == "" {
			continue
		}
		kind, err := conn.Object("org.freedesktop.login1", s.Path).GetProperty("org.freedesktop.login1.Session.Type")
		if name, _ := kind.Value().(string); err == nil && (name == "wayland" || name == "x11" || name == "mir") {
			return true
		}
	}
	return false
}

func hasDisplay(env map[string]string) bool {
	return env["DISPLAY"] != "" || env["WAYLAND_DISPLAY"] != ""
}

func ownDesktop() map[string]string {
	out := map[string]string{}
	for _, name := range desktopNames {
		if value, ok := os.LookupEnv(name); ok {
			out[name] = value
		}
	}
	return out
}

// anotherDesktop says that the desktop has values this process does not have.
// A desktop that is gone is no reason: the Agent works on without it.
func anotherDesktop(own, now map[string]string) bool {
	if !hasDisplay(now) {
		return false
	}
	for _, name := range []string{"DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY", "XDG_SESSION_TYPE"} {
		if now[name] != "" && now[name] != own[name] {
			return true
		}
	}
	return false
}

// withDesktop runs the background Agent and starts the program again in the
// same process when the user's desktop came or changed. It does not return then.
func withDesktop(ctx context.Context, run func(context.Context) error) error {
	own := ownDesktop()
	now, err := managerEnvironment(ctx)
	if err != nil {
		return run(ctx) // no systemd to ask, so nothing to follow
	}
	if !hasDisplay(own) && !hasDisplay(now) && graphicalSession(ctx) {
		for until := time.Now().Add(desktopStartWait); !hasDisplay(now) && time.Now().Before(until) && ctx.Err() == nil; {
			select {
			case <-ctx.Done():
			case <-time.After(desktopStartPoll):
			}
			if next, err := managerEnvironment(ctx); err == nil {
				now = next
			}
		}
	}
	if ctx.Err() == nil && anotherDesktop(own, now) {
		return startAgain(now)
	}
	watched, cancel := context.WithCancel(ctx)
	defer cancel()
	var next atomic.Pointer[map[string]string]
	done := make(chan struct{})
	go func() {
		defer close(done)
		var last map[string]string
		ticker := time.NewTicker(desktopPoll)
		defer ticker.Stop()
		for {
			select {
			case <-watched.Done():
				return
			case <-ticker.C:
			}
			now, err := managerEnvironment(watched)
			if err != nil || !anotherDesktop(own, now) {
				last = nil
				continue
			}
			// Twice the same: a desktop that is starting sets them one by one.
			if last != nil && maps.Equal(last, now) {
				next.Store(&now)
				cancel()
				return
			}
			last = now
		}
	}()
	err = run(watched)
	cancel()
	<-done
	if env := next.Load(); env != nil && ctx.Err() == nil {
		return startAgain(*env)
	}
	return err
}

func startAgain(desktop map[string]string) error {
	log.Printf("state=restarting reason=desktop_session_changed")
	program, err := os.Executable()
	if err != nil {
		return err
	}
	env := []string{}
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); desktop[name] == "" {
			env = append(env, entry)
		}
	}
	for name, value := range desktop {
		env = append(env, name+"="+value)
	}
	return execAgain(program, os.Args, env)
}
