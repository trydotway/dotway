package computer

import (
	"context"
	"image"
	"unsafe"
)

var getWindowDisplayAffinity = user32.NewProc("GetWindowDisplayAffinity")

const windowDisplayAffinityMonitor = 0x1 // WDA_MONITOR: captures show black.

// windowsDisplayAffinity is zero for an ordinary window.
func windowsDisplayAffinity(hwnd uintptr) uint32 {
	var affinity uint32
	if ok, _, _ := getWindowDisplayAffinity.Call(hwnd, uintptr(unsafe.Pointer(&affinity))); ok == 0 {
		return 0
	}
	return affinity
}

// windowsRegionCaptureProtected reports whether a visible window in region is
// shown on the monitor only, so that a capture of it would be black. Windows
// that are left out of captures (WDA_EXCLUDEFROMCAPTURE) do not blacken the
// region and do not count. Occlusion is ignored: the check fails closed.
func windowsRegionCaptureProtected(ctx context.Context, region image.Rectangle) (bool, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return false, err
	}
	defer end()
	stack, err := windowsStack()
	if err != nil {
		return false, err
	}
	for _, item := range stack {
		w := item.window
		if image.Rect(w.X, w.Y, w.X+w.Width, w.Y+w.Height).Overlaps(region) &&
			windowsDisplayAffinity(item.hwnd) == windowDisplayAffinityMonitor {
			return true, nil
		}
	}
	return false, ctx.Err()
}

// WindowCaptureProtected resolves the exact window by identity. Any display
// affinity makes a capture of the window itself blank.
func (winDesktop) WindowCaptureProtected(ctx context.Context, expected Window) (bool, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return false, err
	}
	defer end()
	stack, err := windowsStack()
	if err != nil {
		return false, err
	}
	for _, item := range stack {
		if item.window.WindowID == expected.WindowID && item.window.ScopeID == expected.ScopeID {
			return windowsDisplayAffinity(item.hwnd) != 0, nil
		}
	}
	return false, ErrWindowChanging
}

var _ CaptureProtectionReporter = winDesktop{}
var _ NativeCaptureReporter = winDesktop{}
