//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	// waylandFrameLimit bounds the wait for a frame once consent is given.
	waylandFrameLimit = 10 * time.Second

	gnomeShieldName = "org.gnome.Shell.ScreenShield"
	gnomeShieldPath = dbus.ObjectPath("/org/gnome/ScreenSaver")

	// What was accepted on a real desktop. The portals of older desktops ask
	// again for every session, and no other desktop was tried.
	gnomeOldest         = 46
	screenCastOldest    = 4 // remembers a consent
	remoteDesktopOldest = 2 // remembers a consent

	xorgInstead = "On this computer, sign in with an Xorg session instead (the gear on the sign-in screen)"
)

// waylandBlocked says in plain words why Dotway cannot show and control this
// Wayland desktop. Empty means that it can, and allows nothing by itself: the
// person allows pictures and input in the dialogs of GNOME. Tests replace it.
var waylandBlocked = (&waylandDesktop{}).blocked

// waylandDesktop remembers a good answer for as long as the session is the
// same, and another one for a moment: GNOME may still be starting.
type waylandDesktop struct {
	mu      sync.Mutex
	session string
	reason  string
	at      time.Time
}

func (d *waylandDesktop) blocked(ctx context.Context) string {
	if !waylandPipeWireAvailable() {
		return "this build of Dotway has no picture and input for Wayland. The Dotway App for Linux (.deb) has it for GNOME 46 or newer. " + xorgInstead
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	session := os.Getenv("WAYLAND_DISPLAY") + "\x00" + os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if d.session == session && !d.at.IsZero() && (d.reason == "" || time.Since(d.at) < 10*time.Second) {
		return d.reason
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	reason := gnomeWaylandBlocked(ctx)
	if ctx.Err() == nil {
		d.session, d.reason, d.at = session, reason, time.Now()
	}
	return reason
}

func gnomeWaylandBlocked(ctx context.Context) string {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return "Wayland session D-Bus is unavailable"
	}
	defer conn.Close()
	var version string
	if err := conn.Object("org.gnome.Shell", "/org/gnome/Shell").
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", dbus.FlagNoAutoStart, "org.gnome.Shell", "ShellVersion").Store(&version); err != nil {
		return "on Wayland, Dotway works with GNOME 46 or newer only, and this desktop is not GNOME. " + xorgInstead
	}
	major, _, _ := strings.Cut(version, ".")
	if n, err := strconv.Atoi(major); err != nil || n < gnomeOldest {
		return "on Wayland, Dotway needs GNOME 46 or newer (Ubuntu 24.04), and this is GNOME " + version + ". " + xorgInstead
	}
	for _, need := range []struct {
		iface  string
		oldest uint32
	}{{portalScreenCastIface, screenCastOldest}, {portalRemoteDesktopIface, remoteDesktopOldest}} {
		if got, err := portalInterfaceVersion(ctx, conn, need.iface); err != nil || got < need.oldest {
			return "the dialogs of GNOME that allow pictures and input (xdg-desktop-portal and xdg-desktop-portal-gnome) are missing or too old. " + xorgInstead
		}
	}
	return ""
}

// waylandShareRoute reports whether this call may use the pictures that the
// person allows in a dialog of GNOME.
func waylandShareRoute(ctx context.Context) bool {
	return PortalDisplayObservation(ctx) && waylandBlocked(ctx) == ""
}

// waylandInputRoute is the same for mouse and keyboard.
func waylandInputRoute(ctx context.Context) bool {
	return PortalInput(ctx) && waylandBlocked(ctx) == ""
}

// waylandQuestion reports whether this call may ask the person on the badge.
// It only needs an unlocked desktop. It opens nothing else.
func waylandQuestion(ctx context.Context) bool {
	return LocalQuestion(ctx) && waylandBlocked(ctx) == ""
}

type sessionProtection func(context.Context) (protected bool, reason string, known bool)

// waylandUnlocked is stricter than the X11 check: a session state that cannot
// be read counts as locked. A terminal in GNOME has no XDG_SESSION_ID, so the
// graphical session of the user is looked up as well.
func waylandUnlocked(ctx context.Context) error {
	return waylandUnlockedWith(ctx, linuxSessionProtection, linuxUserSessionProtection, gnomeShieldProtection)
}

func waylandUnlockedWith(ctx context.Context, own, user, shield sessionProtection) error {
	protected, reason, known := own(ctx)
	if !known {
		protected, reason, known = user(ctx)
	}
	if !known {
		return fmt.Errorf("%w: %w: could not confirm that the Linux graphical session is active and unlocked", ErrUnavailable, ErrProtectedSurface)
	}
	if !protected {
		// The shield can cover the screen before logind reports the lock.
		protected, reason, _ = shield(ctx)
	}
	if protected {
		if reason == "" {
			reason = "Linux graphical session is locked or inactive"
		}
		return fmt.Errorf("%w: %w: %s", ErrUnavailable, ErrProtectedSurface, reason)
	}
	return nil
}

// gnomeShieldProtection asks a running GNOME Shell only. It never starts the
// separate org.gnome.ScreenSaver helper.
func gnomeShieldProtection(ctx context.Context) (bool, string, bool) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return false, "", false
	}
	defer conn.Close()
	return gnomeShieldOn(ctx, conn)
}

func gnomeShieldOn(ctx context.Context, conn *dbus.Conn) (bool, string, bool) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var active bool
	if err := conn.Object(gnomeShieldName, gnomeShieldPath).
		CallWithContext(ctx, "org.gnome.ScreenSaver.GetActive", dbus.FlagNoAutoStart).Store(&active); err != nil {
		return false, "", false
	}
	return active, "the GNOME lock screen or screen saver covers the desktop", true
}

// captureWayland returns one allowed frame, or no pixels.
func captureWayland(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	if os.Geteuid() == 0 {
		return nil, fmt.Errorf("%w: Wayland ScreenCast requires the active unprivileged desktop user", ErrUnavailable)
	}
	// The shared connection stays open. A dialog that ended unanswered leaves
	// its request pending, and xdg-desktop-portal-gnome 46 crashes when the
	// connection of a pending request goes away.
	conn, err := dbus.SessionBus()
	if err != nil {
		return nil, fmt.Errorf("%w: Wayland session D-Bus is unavailable", ErrUnavailable)
	}
	version, err := portalInterfaceVersion(ctx, conn, portalScreenCastIface)
	if err != nil || version == 0 {
		return nil, fmt.Errorf("%w: xdg-desktop-portal ScreenCast is unavailable", ErrUnavailable)
	}
	return captureWaylandShare(ctx, conn, newWaylandPipeWireFrameSource(), waylandUnlocked, region)
}

func clearFrame(img image.Image) {
	if rgba, ok := img.(*image.RGBA); ok && rgba != nil {
		clear(rgba.Pix)
	}
}

// waylandBoundedSource stops a granted stream that never delivers a frame.
type waylandBoundedSource struct {
	waylandPipeWireFrameSource
	limit time.Duration
}

func (s waylandBoundedSource) ReadFrame(ctx context.Context, remote *os.File, streams []waylandScreenCastStream) (image.Image, error) {
	if s.waylandPipeWireFrameSource == nil {
		return nil, fmt.Errorf("%w: PipeWire frame source unavailable", ErrUnavailable)
	}
	bounded, cancel := context.WithTimeout(ctx, s.limit)
	defer cancel()
	reportCaptureTime(ctx, time.Now())
	img, err := s.waylandPipeWireFrameSource.ReadFrame(bounded, remote, streams)
	if err != nil && ctx.Err() == nil && errors.Is(bounded.Err(), context.DeadlineExceeded) {
		clearFrame(img)
		return nil, fmt.Errorf("%w: the shared monitor delivered no frame in %s", ErrUnavailable, s.limit)
	}
	return img, err
}
