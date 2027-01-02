//go:build linux && !android

package computer

import (
	"context"
	"os"
	"strings"

	"github.com/godbus/dbus/v5"
)

// linuxSessionProtection performs a read-only systemd-logind check before
// capture. It never unlocks, activates, or mutates a user session. Unknown
// state remains unknown so non-systemd X11 sessions use native availability
// checks instead of being rejected speculatively.
func linuxSessionProtection(ctx context.Context) (protected bool, reason string, known bool) {
	sessionID := strings.TrimSpace(os.Getenv("XDG_SESSION_ID"))
	if sessionID == "" {
		return false, "", false
	}
	conn, err := dbus.SystemBus()
	if err != nil {
		return false, "", false
	}
	manager := conn.Object("org.freedesktop.login1", dbus.ObjectPath("/org/freedesktop/login1"))
	var path dbus.ObjectPath
	call := manager.CallWithContext(ctx, "org.freedesktop.login1.Manager.GetSession", 0, sessionID)
	if call.Err != nil || call.Store(&path) != nil || !path.IsValid() {
		return false, "", false
	}
	return logindSessionProtection(ctx, conn, path)
}

// linuxUserSessionProtection finds the graphical session of the current user
// when the process itself carries no session ID, as in a GNOME terminal.
func linuxUserSessionProtection(ctx context.Context) (protected bool, reason string, known bool) {
	conn, err := dbus.SystemBus()
	if err != nil {
		return false, "", false
	}
	manager := conn.Object("org.freedesktop.login1", dbus.ObjectPath("/org/freedesktop/login1"))
	var user dbus.ObjectPath
	if err := manager.CallWithContext(ctx, "org.freedesktop.login1.Manager.GetUser", 0, uint32(os.Getuid())).Store(&user); err != nil || !user.IsValid() {
		return false, "", false
	}
	var value dbus.Variant
	if err := conn.Object("org.freedesktop.login1", user).
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, "org.freedesktop.login1.User", "Display").Store(&value); err != nil {
		return false, "", false
	}
	path, ok := logindDisplaySession(value.Value())
	if !ok {
		return false, "", false
	}
	return logindSessionProtection(ctx, conn, path)
}

// logindDisplaySession reads the (so) value of User.Display. A user without a
// graphical session has an empty ID and the path "/".
func logindDisplaySession(value any) (dbus.ObjectPath, bool) {
	pair, ok := value.([]any)
	if !ok || len(pair) != 2 {
		return "", false
	}
	id, _ := pair[0].(string)
	path, _ := pair[1].(dbus.ObjectPath)
	return path, id != "" && path.IsValid() && path != "/"
}

func logindSessionProtection(ctx context.Context, conn *dbus.Conn, path dbus.ObjectPath) (protected bool, reason string, known bool) {
	obj := conn.Object("org.freedesktop.login1", path)
	readBool := func(name string) (bool, bool) {
		var value dbus.Variant
		call := obj.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, "org.freedesktop.login1.Session", name)
		if call.Err != nil || call.Store(&value) != nil {
			return false, false
		}
		result, ok := value.Value().(bool)
		return result, ok
	}
	if locked, ok := readBool("LockedHint"); ok && locked {
		return true, "Linux graphical session is locked", true
	}
	if active, ok := readBool("Active"); ok {
		if !active {
			return true, "Linux graphical session is not active", true
		}
		return false, "", true
	}
	return false, "", false
}
