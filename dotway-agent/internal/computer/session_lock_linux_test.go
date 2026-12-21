//go:build linux && !android

package computer

import (
	"context"
	"errors"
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
	if !errors.Is(err, ErrProtectedSurface) {
		t.Fatalf("inactive session error=%v", err)
	}
}
