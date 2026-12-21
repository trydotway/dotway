package computer

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestWindowsProtectedSurfaceProcess(t *testing.T) {
	for _, name := range []string{
		"LockApp.exe", "C:\\Windows\\SystemApps\\Microsoft.LockApp_cw5n1h2txyewy\\LockApp.exe",
		"LOGONUI.EXE", "winlogon.exe", "CredentialUIBroker.exe", "consent.exe",
	} {
		if !windowsProtectedSurfaceProcess(name) {
			t.Errorf("protected Windows surface %q was accepted", name)
		}
	}
	for _, name := range []string{"notepad.exe", "msedge.exe", "explorer.exe", "dotway.exe", ""} {
		if windowsProtectedSurfaceProcess(name) {
			t.Errorf("ordinary/non-authentication process %q was classified as protected surface", name)
		}
	}
}

// This read-only probe is run while the approved Windows test host is on its
// lock screen. It sends no input and captures no image. Both capability and
// active-window paths must fail closed instead of publishing LockApp as an
// in-scope application or returning protected black pixels as a valid frame.
func TestNativeWindowsLockedSurfaceGuard(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_LOCKED_SURFACE_QA") != "1" {
		t.Skip("set DOTWAY_NATIVE_LOCKED_SURFACE_QA=1 only on an approved locked Windows fixture")
	}
	backend := winDesktop{}
	if err := backend.CheckCaptureSession(t.Context()); !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrProtectedSurface) || !strings.Contains(err.Error(), "locked or a protected authentication surface") {
		t.Fatalf("capture session guard returned %v, want protected-surface ErrUnavailable", err)
	}
	if _, err := backend.ActiveWindow(t.Context()); !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrProtectedSurface) || !strings.Contains(err.Error(), "locked or a protected authentication surface") {
		t.Fatalf("active window returned %v, want protected-surface ErrUnavailable", err)
	}
	if _, err := backend.BeginControl(t.Context(), ControlIndicatorRequest{Mode: ControlObserving}); !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrProtectedSurface) || !strings.Contains(err.Error(), "locked or a protected authentication surface") {
		t.Fatalf("Golden Control began on a protected surface: %v", err)
	}
}

func TestGoldenControlBrandAssetDecodes(t *testing.T) {
	assets, err := badgeAssets()
	logo := assets[0]
	if err != nil {
		t.Fatal(err)
	}
	if bounds := logo.Bounds(); bounds.Dx() < 100 || bounds.Dy() < 100 {
		t.Fatalf("embedded Dotway brand asset is unexpectedly small: %v", bounds)
	}
}
