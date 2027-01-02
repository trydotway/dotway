//go:build linux && !android && cgo && pipewire

package computer

import (
	"context"
	"errors"
	"image"
	"strings"
	"testing"
	"time"
)

// The badge stands for a picture only on the route that takes it off the screen
// first, and never for an input.
func TestWaylandBadgeStandsForAPictureOnlyOnTheShareRoute(t *testing.T) {
	stopped := make(chan struct{})
	close(stopped)
	// A state that passes the check meets the local Stop.
	badge := &waylandBadge{stop: stopped, done: make(chan struct{})}
	marked := WithPortalDisplayObservation(t.Context())
	for _, c := range []struct {
		name string
		ctx  context.Context
		mode ControlMode
		here bool
		want error
	}{
		{"picture", marked, ControlObserving, true, ErrLocalStop},
		{"waiting", t.Context(), ControlStandby, false, ErrLocalStop},
		{"unmarked call", t.Context(), ControlObserving, true, ErrUnavailable},
		{"another desktop", marked, ControlObserving, false, ErrUnavailable},
		{"input", marked, ControlControlling, true, ErrUnavailable},
	} {
		onGNOME(t, c.here)
		if err := badge.Present(c.ctx, c.mode); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

func TestWaylandNeedsGNOMEAndAMark(t *testing.T) {
	screen, remote := uint32(5), uint32(2)
	waylandPortalFixture(t, &screen, &remote)
	marked := WithPortalDisplayObservation(t.Context())
	if err := (x11{}).CheckCaptureSession(marked); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrConsentRequired) || !strings.Contains(err.Error(), "not GNOME") || !strings.Contains(err.Error(), "Xorg") {
		t.Fatalf("another desktop: %v", err)
	}
	if img, err := (x11{}).Capture(marked, nil); img != nil || !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "not GNOME") {
		t.Fatalf("another desktop: img=%v err=%v", img, err)
	}

	onGNOME(t, true)
	if status := (x11{}).ConsentStatus(t.Context()); len(status.QualifiedTargetKinds) != 0 || status.State != "consent_required" || !strings.Contains(status.Reason, "desktop_use") {
		t.Fatalf("status=%+v", status)
	}
	// Element lists, watching and looking around carry no mark.
	if err := (x11{}).CheckCaptureSession(t.Context()); !errors.Is(err, ErrConsentRequired) {
		t.Fatalf("unmarked call: %v", err)
	}
	if img, err := (x11{}).Capture(t.Context(), nil); img != nil || !errors.Is(err, ErrConsentRequired) {
		t.Fatalf("unmarked capture: img=%v err=%v", img, err)
	}
	region := image.Rect(0, 0, 10, 10)
	if img, err := (x11{}).Capture(marked, &region); img != nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("region without a permission: img=%v err=%v", img, err)
	}
	if img, err := (x11{}).CaptureNative(marked, nil); img != nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("native capture: img=%v err=%v", img, err)
	}
	if grant, err := (x11{}).OpenPortalCapture(marked); grant != nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("display runtime: grant=%v err=%v", grant, err)
	}
	// This bus has no known login session, which counts as locked.
	for _, mode := range []ControlMode{ControlControlling, ControlObserving} {
		if lease, err := (x11{}).BeginControl(marked, ControlIndicatorRequest{Mode: mode}); lease != nil || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: lease=%v err=%v", mode, lease, err)
		}
	}
}

// GNOME may still be starting when Dotway looks for the first time, and the
// portal may be gone for a moment later on.
func TestWaylandDesktopIsAskedAgainUntilItIsReady(t *testing.T) {
	screen, remote := uint32(5), uint32(2)
	conn := waylandPortalFixture(t, &screen, &remote)
	d := &waylandDesktop{}
	if got := d.blocked(t.Context()); !strings.Contains(got, "not GNOME") {
		t.Fatalf("no shell yet: %q", got)
	}
	exportShell(t, conn, "46.0")
	if got := d.blocked(t.Context()); got == "" {
		t.Fatal("asked again at once")
	}
	d.at = d.at.Add(-time.Minute)
	if got := d.blocked(t.Context()); got != "" {
		t.Fatalf("ready: %q", got)
	}
	_ = conn.Close()
	d.at = d.at.Add(-time.Hour)
	if got := d.blocked(t.Context()); got != "" {
		t.Fatalf("a portal that is gone for a moment: %q", got)
	}
	t.Setenv("WAYLAND_DISPLAY", "wayland-other")
	if got := d.blocked(t.Context()); got == "" {
		t.Fatal("another session took the answer of the old one")
	}
}
