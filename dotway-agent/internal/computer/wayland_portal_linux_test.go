//go:build linux && !android

package computer

import (
	"errors"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

func exportPortalVersions(t *testing.T, conn *dbus.Conn, screen, remote *uint32) {
	t.Helper()
	props := prop.Map{}
	if screen != nil {
		props[portalScreenCastIface] = map[string]*prop.Prop{
			"version": {Value: *screen, Emit: prop.EmitConst},
		}
	}
	if remote != nil {
		props[portalRemoteDesktopIface] = map[string]*prop.Prop{
			"version": {Value: *remote, Emit: prop.EmitConst},
		}
	}
	if _, err := prop.Export(conn, portalDesktopPath, props); err != nil {
		t.Fatal(err)
	}
}

func waylandPortalFixture(t *testing.T, screen, remote *uint32) {
	t.Helper()
	address := startPrivateDBus(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", address)
	t.Setenv("XDG_SESSION_TYPE", "wayland")
	t.Setenv("WAYLAND_DISPLAY", "wayland-spec006")
	t.Setenv("XDG_CURRENT_DESKTOP", "GNOME")
	t.Setenv("DISPLAY", "")

	conn, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	reply, err := conn.RequestName(portalDesktopName, dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("request %s: reply=%v err=%v", portalDesktopName, reply, err)
	}
	exportPortalVersions(t, conn, screen, remote)
}

func TestWaylandPortalConsentStatusIsReadOnlyAndExplicit(t *testing.T) {
	if got := (x11{}).ConsentStatus(t.Context()); got.Platform != "x11" || got.State != "not_required" {
		t.Fatalf("ordinary X11 status=%+v", got)
	}

	t.Run("portal missing", func(t *testing.T) {
		address := startPrivateDBus(t)
		t.Setenv("DBUS_SESSION_BUS_ADDRESS", address)
		t.Setenv("XDG_SESSION_TYPE", "wayland")
		t.Setenv("WAYLAND_DISPLAY", "wayland-spec006")
		t.Setenv("DISPLAY", "")
		got := (x11{}).ConsentStatus(t.Context())
		if got.Platform != "wayland" || got.State != "unavailable" || got.ScreenCapturePortal || got.InputPortal ||
			!strings.Contains(got.Reason, "not running") {
			t.Fatalf("missing portal status=%+v", got)
		}
	})

	t.Run("screen only", func(t *testing.T) {
		screen := uint32(5)
		waylandPortalFixture(t, &screen, nil)
		got := (x11{}).ConsentStatus(t.Context())
		if got.State != "unavailable" || !got.ScreenCapturePortal || got.InputPortal ||
			got.ScreenCastVersion != 5 || got.RemoteDesktopVersion != 0 ||
			got.PortalService != portalDesktopName || len(got.QualifiedTargetKinds) != 0 ||
			!strings.Contains(got.Reason, "RemoteDesktop") {
			t.Fatalf("partial portal status=%+v", got)
		}
		err := (x11{}).CheckCaptureSession(t.Context())
		if waylandPipeWireAvailable() {
			if err != nil {
				t.Fatalf("pipewire-tagged ScreenCast observation should proceed to portal consent: %v", err)
			}
		} else if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("default build unexpectedly admitted Wayland capture: %v", err)
		}
	})

	t.Run("screen and input require local consent", func(t *testing.T) {
		screen, remote := uint32(5), uint32(2)
		waylandPortalFixture(t, &screen, &remote)
		got := (x11{}).ConsentStatus(t.Context())
		if got.Platform != "wayland" || got.State != "consent_required" ||
			!got.ScreenCapturePortal || !got.InputPortal ||
			got.Desktop != "GNOME" || got.PortalService != portalDesktopName ||
			got.ScreenCastVersion != 5 || got.RemoteDesktopVersion != 2 ||
			len(got.QualifiedTargetKinds) != 0 || !strings.Contains(got.Reason, "local user") {
			t.Fatalf("ready portal status=%+v", got)
		}
		err := (x11{}).CheckCaptureSession(t.Context())
		if waylandPipeWireAvailable() {
			if err != nil {
				t.Fatalf("pipewire-tagged ScreenCast observation should proceed to portal consent: %v", err)
			}
		} else if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "local user") {
			t.Fatalf("default build did not remain fail-closed before consent: %v", err)
		}
	})
}

func TestWaylandPortalVersionTypeIsValidated(t *testing.T) {
	address := startPrivateDBus(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", address)
	t.Setenv("XDG_SESSION_TYPE", "wayland")
	t.Setenv("WAYLAND_DISPLAY", "wayland-spec006")

	conn, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if reply, err := conn.RequestName(portalDesktopName, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatal(reply, err)
	}
	props := prop.Map{
		portalScreenCastIface: map[string]*prop.Prop{
			"version": {Value: "not-a-version", Emit: prop.EmitConst},
		},
	}
	if _, err := prop.Export(conn, portalDesktopPath, props); err != nil {
		t.Fatal(err)
	}
	got := (x11{}).ConsentStatus(t.Context())
	if got.State != "unavailable" || got.ScreenCapturePortal || !strings.Contains(got.Reason, "ScreenCast") {
		t.Fatalf("invalid portal version accepted: %+v", got)
	}
}
