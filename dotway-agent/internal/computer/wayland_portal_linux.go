//go:build linux && !android

package computer

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/godbus/dbus/v5"
)

const (
	portalDesktopName        = "org.freedesktop.portal.Desktop"
	portalDesktopPath        = dbus.ObjectPath("/org/freedesktop/portal/desktop")
	portalScreenCastIface    = "org.freedesktop.portal.ScreenCast"
	portalRemoteDesktopIface = "org.freedesktop.portal.RemoteDesktop"
)

var waylandPortalProbeSlot = make(chan struct{}, 1)
var _ ConsentStatusReporter = x11{}

func waylandSession() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("XDG_SESSION_TYPE")), "wayland") ||
		strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != ""
}

func (x11) ConsentStatus(ctx context.Context) ConsentStatus {
	if !waylandSession() {
		return ConsentStatus{Platform: "x11", State: "not_required", Reason: "X11 does not use the Wayland portal consent flow"}
	}
	status := ConsentStatus{Platform: "wayland", State: "unavailable"}
	if os.Geteuid() == 0 {
		status.Reason = "Wayland portal consent requires the active unprivileged desktop user"
		return status
	}
	if err := ctx.Err(); err != nil {
		status.Reason = "Wayland portal preflight was canceled"
		return status
	}
	select {
	case waylandPortalProbeSlot <- struct{}{}:
		defer func() { <-waylandPortalProbeSlot }()
	default:
		status.Reason = "Wayland portal preflight is already running"
		return status
	}

	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		status.Reason = "Wayland session D-Bus is unavailable"
		return status
	}
	defer conn.Close()

	var owned bool
	call := conn.Object("org.freedesktop.DBus", dbus.ObjectPath("/org/freedesktop/DBus")).
		CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", 0, portalDesktopName)
	if err := call.Store(&owned); err != nil || !owned {
		status.Reason = "xdg-desktop-portal is not running in this Wayland session"
		return status
	}

	screenVersion, err := portalInterfaceVersion(ctx, conn, portalScreenCastIface)
	if err != nil || screenVersion == 0 {
		status.Reason = "xdg-desktop-portal ScreenCast is unavailable"
		return status
	}
	inputVersion, err := portalInterfaceVersion(ctx, conn, portalRemoteDesktopIface)
	if err != nil || inputVersion == 0 {
		status.ScreenCapturePortal = true
		status.Reason = "xdg-desktop-portal RemoteDesktop is unavailable"
		return status
	}
	status.ScreenCapturePortal = true
	status.InputPortal = true
	status.State = "consent_required"
	status.Reason = "Wayland ScreenCast and RemoteDesktop portals are available; the local user must approve the portal consent prompt before Computer Use can start"
	return status
}

func portalInterfaceVersion(ctx context.Context, conn *dbus.Conn, iface string) (uint32, error) {
	if conn == nil {
		return 0, fmt.Errorf("%w: session D-Bus is unavailable", ErrUnavailable)
	}
	var value dbus.Variant
	call := conn.Object(portalDesktopName, portalDesktopPath).
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, iface, "version")
	if err := call.Store(&value); err != nil {
		return 0, err
	}
	version, ok := value.Value().(uint32)
	if !ok {
		return 0, fmt.Errorf("%w: invalid %s portal version type", ErrUnavailable, iface)
	}
	return version, nil
}
