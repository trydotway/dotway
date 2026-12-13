package computer

import (
	"image"
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestNativeWindowsShellSurfacePolicy is read-only (T605/FR-045): it captures
// only the taskbar rectangle with nothing approved, under the masked and the
// visible policy, and keeps pixel statistics, never the pixels themselves.
//
//	DOTWAY_NATIVE_FIXTURE_SHELL=1 computer.test.exe -test.run TestNativeWindowsShellSurfacePolicy -test.v
func TestNativeWindowsShellSurfacePolicy(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_FIXTURE_SHELL") != "1" {
		t.Skip("set DOTWAY_NATIVE_FIXTURE_SHELL=1 for the read-only taskbar masking check")
	}
	ctx := t.Context()
	desktop := New()
	before, beforeErr := desktop.ActiveWindow(ctx)
	class, _ := windows.UTF16PtrFromString("Shell_TrayWnd")
	tray, _, _ := user32.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(class)), 0)
	if tray == 0 {
		t.Skip("no taskbar window in this session")
	}
	end, err := beginWindows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	trayWindow, err := describeWindowsWindow(tray, false)
	explorer := windowsExplorerScopeID()
	end()
	if err != nil {
		t.Fatal(err)
	}
	if trayWindow.Controllable || !windowsShellSurface("Shell_TrayWnd", trayWindow, explorer) {
		t.Fatalf("taskbar identity is not the system Explorer shell: %+v (explorer scope %q)", trayWindow, explorer)
	}
	region := image.Rect(trayWindow.X, trayWindow.Y, trayWindow.X+trayWindow.Width, trayWindow.Y+trayWindow.Height)
	nothingApproved := func(Window) bool { return false }
	stats := func(img image.Image) (nonBlack int, total int) {
		b := img.Bounds()
		for y := b.Min.Y; y < b.Max.Y; y += 2 {
			for x := b.Min.X; x < b.Max.X; x += 2 {
				r, g, bl, _ := img.At(x, y).RGBA()
				total++
				if r|g|bl != 0 {
					nonBlack++
				}
			}
		}
		return nonBlack, total
	}
	scoped := desktop.(ScopedDesktop)
	masked, err := scoped.CaptureScoped(WithShellSurfaces(ctx, false), region, nothingApproved)
	if err != nil {
		t.Fatal(err)
	}
	if n, total := stats(masked); n != 0 {
		t.Fatalf("masked policy revealed %d/%d taskbar samples", n, total)
	}
	visible, err := scoped.CaptureScoped(WithShellSurfaces(ctx, true), region, nothingApproved)
	if err != nil {
		t.Fatal(err)
	}
	n, total := stats(visible)
	if n == 0 {
		t.Fatalf("visible policy rendered no taskbar pixels (%d samples)", total)
	}
	after, afterErr := desktop.ActiveWindow(ctx)
	unchanged := beforeErr != nil || afterErr != nil || before.WindowID == after.WindowID
	if !unchanged {
		t.Fatalf("read-only shell check changed the foreground window")
	}
	evidence(t, "t605_windows_shell_surface_policy", map[string]any{
		"taskbar": trayWindow.Bounds, "masked_non_black": 0, "visible_non_black": n, "samples": total,
		"foreground_unchanged": unchanged,
	})
}
