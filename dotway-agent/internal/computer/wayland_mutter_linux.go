//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// Every input that a program makes on GNOME needs a remote desktop session of
// Mutter, whatever way it takes: the RemoteDesktop portal, libei, GNOME Remote
// Desktop or Mutter's own interface.
const (
	mutterRemoteName = "org.gnome.Mutter.RemoteDesktop"
	mutterRemotePath = dbus.ObjectPath("/org/gnome/Mutter/RemoteDesktop")
	mutterCastName   = "org.gnome.Mutter.ScreenCast"
	mutterCastPath   = dbus.ObjectPath("/org/gnome/Mutter/ScreenCast")
)

var busNode = regexp.MustCompile(`<node name="([^"/]+)"`)

func busChildren(ctx context.Context, conn *dbus.Conn, name string, path dbus.ObjectPath) ([]string, error) {
	var raw string
	if err := conn.Object(name, path).
		CallWithContext(ctx, "org.freedesktop.DBus.Introspectable.Introspect", dbus.FlagNoAutoStart).Store(&raw); err != nil {
		return nil, err
	}
	if !strings.Contains(raw, "<node") {
		return nil, errors.New("unreadable list of objects")
	}
	var names []string
	for _, match := range busNode.FindAllStringSubmatch(raw, -1) {
		names = append(names, match[1])
	}
	return names, nil
}

// mutterSessions names the open remote desktop sessions of GNOME.
func mutterSessions(ctx context.Context, conn *dbus.Conn) ([]string, error) {
	return busChildren(ctx, conn, mutterRemoteName, mutterRemotePath+"/Session")
}

// mutterSessionIdle says that a session was never started. Mutter looks at that
// before it looks at who asks, and refuses a motion by nothing in both cases.
func mutterSessionIdle(ctx context.Context, conn *dbus.Conn, name string) bool {
	err := conn.Object(mutterRemoteName, mutterRemotePath+dbus.ObjectPath("/Session/"+name)).
		CallWithContext(ctx, mutterRemoteName+".Session.NotifyPointerMotionRelative", dbus.FlagNoAutoStart, 0.0, 0.0).Err
	var refused dbus.Error
	return errors.As(err, &refused) && refused.Name == "org.freedesktop.DBus.Error.Failed" &&
		len(refused.Body) > 0 && refused.Body[0] == "Session not started"
}

// closeIdleMutterSession ends a session that nobody started and nobody will.
// xdg-desktop-portal-gnome 46 leaves one behind each time a person cancels its
// Remote Desktop dialog: it asks Mutter to stop the session, Mutter refuses that
// before the start, and the session stays until the person signs out. While it
// is there, no click on the badge could be told from an injected one.
//
// Mutter ends such a session together with a screen cast that belongs to it. So
// this announces one, which shows and records nothing, and leaves the bus. For a
// session that was started, or has a screen cast, Mutter refuses.
func closeIdleMutterSession(ctx context.Context, name string) error {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return err
	}
	defer conn.Close()
	if !mutterSessionIdle(ctx, conn, name) {
		return errors.New("the session is in use")
	}
	session := mutterRemotePath + dbus.ObjectPath("/Session/"+name)
	var id dbus.Variant
	if err := conn.Object(mutterRemoteName, session).
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", dbus.FlagNoAutoStart, mutterRemoteName+".Session", "SessionId").Store(&id); err != nil {
		return err
	}
	return conn.Object(mutterCastName, mutterCastPath).
		CallWithContext(ctx, mutterCastName+".CreateSession", dbus.FlagNoAutoStart, map[string]dbus.Variant{"remote-desktop-session-id": id}).Err
}

// clearMutterSessions returns when Mutter has let go of these sessions. Those
// that were never started it ends itself.
func clearMutterSessions(ctx context.Context, conn *dbus.Conn, names []string) {
	tried := map[string]bool{}
	for ctx.Err() == nil {
		open, err := mutterSessions(ctx, conn)
		if err != nil {
			return
		}
		left := false
		for _, name := range names {
			if !slices.Contains(open, name) {
				continue
			}
			left = true
			if !tried[name] && mutterSessionIdle(ctx, conn, name) {
				tried[name] = true
				_ = closeIdleMutterSession(ctx, name)
			}
		}
		if !left {
			return
		}
		pause(ctx, 10*time.Millisecond)
	}
}

// newMutterSession names the session that came since then. With more than one
// it is not known whose they are.
func newMutterSession(ctx context.Context, conn *dbus.Conn, before []string) []string {
	now, _ := mutterSessions(ctx, conn)
	came := slices.DeleteFunc(now, func(name string) bool { return slices.Contains(before, name) })
	if len(came) != 1 {
		return nil
	}
	return came
}
