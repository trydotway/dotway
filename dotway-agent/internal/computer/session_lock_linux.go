//go:build linux && !android

package computer

import (
	"context"
	"os"
	"strings"

	"github.com/godbus/dbus/v5"
)

// linuxSessionProtection performs a read-only login1 check before any desktop
// capture. It never unlocks a session or opens a protected surface. Unknown
// state is reported as unknown so existing non-systemd X11 sessions can still
// use the normal native availability checks.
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
	if call := manager.CallWithContext(ctx, "org.freedesktop.login1.Manager.GetSession", 0, sessionID); call.Err != nil || call.Store(&path) != nil || !path.IsValid() {
		return false, "", false
	}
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
