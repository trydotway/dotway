//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestLinuxCaptureSessionRejectsKnownLockedSessionBeforeOpeningDisplay(t *testing.T) {
	d := x11{}
	err := d.checkCaptureSession(t.Context(), func(context.Context) (bool, string, bool) {
		return true, "fixture session is locked", true
	})
	if !errors.Is(err, ErrProtectedSurface) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("locked session error=%v", err)
	}
}

func TestLinuxCaptureSessionRejectsKnownInactiveSessionBeforeOpeningDisplay(t *testing.T) {
	d := x11{}
	err := d.checkCaptureSession(t.Context(), func(context.Context) (bool, string, bool) {
		return true, "fixture session is inactive", true
	})
	if !errors.Is(err, ErrProtectedSurface) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("inactive session error=%v", err)
	}
}

func TestLinuxCaptureSessionUnknownProtectionFallsThroughToNativeAvailability(t *testing.T) {
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("XDG_SESSION_TYPE", "")
	err := (x11{}).checkCaptureSession(t.Context(), func(context.Context) (bool, string, bool) {
		return false, "", false
	})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unknown/headless session error=%v", err)
	}
}

func TestLinuxNativeActiveSessionProtection(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_SESSION_TEST") != "1" {
		t.Skip("set DOTWAY_NATIVE_SESSION_TEST=1 on an authorized active graphical session")
	}
	protected, reason, known := linuxSessionProtection(t.Context())
	t.Logf("session_protection known=%v protected=%v reason=%q session_id=%q",
		known, protected, reason, os.Getenv("XDG_SESSION_ID"))
	if !known {
		t.Fatal("systemd-logind session state is unknown")
	}
	if protected {
		t.Fatalf("authorized fixture session unexpectedly protected: %s", reason)
	}
	if err := New().CheckCaptureSession(t.Context()); err != nil {
		t.Fatalf("active authorized session rejected: %v", err)
	}
}
