//go:build windows

package computer

import (
	"fmt"
	"image"
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

const monitorDPIEffective = 0

var (
	shcore           = windows.NewLazySystemDLL("shcore.dll")
	getDpiForMonitor = shcore.NewProc("GetDpiForMonitor")
)

type nativeMonitorDiagnostic struct {
	display Display
	dpiX    uint32
	dpiY    uint32
}

type nativeMonitorDiagnostics struct {
	items []nativeMonitorDiagnostic
	err   error
}

var nativeMonitorDiagnosticCallback = windows.NewCallback(func(monitor, _, _ uintptr, list *nativeMonitorDiagnostics) uintptr {
	var info monitorInfo
	info.size = uint32(unsafe.Sizeof(info))
	ok, _, callErr := getMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		list.err = winError("GetMonitorInfoW", callErr)
		return 0
	}
	var x, y uint32
	status, _, _ := getDpiForMonitor.Call(monitor, monitorDPIEffective, uintptr(unsafe.Pointer(&x)), uintptr(unsafe.Pointer(&y)))
	if status != 0 || x == 0 || y == 0 {
		list.err = fmt.Errorf("GetDpiForMonitor failed with HRESULT 0x%x", status)
		return 0
	}
	list.items = append(list.items, nativeMonitorDiagnostic{
		display: Display{
			ID:      windows.UTF16ToString(info.device[:]),
			Primary: info.flags&1 != 0,
			Bounds:  BoundsOf(info.monitor.image()),
		},
		dpiX: x,
		dpiY: y,
	})
	return 1
})

// TestNativeWindowsDisplayTopologyDiagnostic is read-only. It enumerates the
// physical monitor topology and effective per-monitor DPI without capturing
// pixels, posting input, activating a window or changing display settings.
func TestNativeWindowsDisplayTopologyDiagnostic(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_FIXTURE_WINDOWS_DISPLAY") != "1" {
		t.Skip("set DOTWAY_NATIVE_FIXTURE_WINDOWS_DISPLAY=1 for the read-only physical display diagnostic")
	}
	ctx := t.Context()
	desktop := New()
	before, beforeErr := desktop.ActiveWindow(ctx)

	if err := getDpiForMonitor.Find(); err != nil {
		t.Fatalf("GetDpiForMonitor is unavailable: %v", err)
	}
	end, err := beginWindows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var list nativeMonitorDiagnostics
	ok, _, callErr := enumMonitors.Call(0, 0, nativeMonitorDiagnosticCallback, uintptr(unsafe.Pointer(&list)))
	// Read the virtual desktop on the same per-monitor-DPI-aware thread as
	// production callers; after end() it is in logical (scaled) pixels.
	virtual := virtualWindowsBounds()
	end()
	if list.err != nil {
		t.Fatal(list.err)
	}
	if ok == 0 {
		t.Fatal(winError("EnumDisplayMonitors", callErr))
	}
	if len(list.items) == 0 {
		t.Fatal("Windows reported no physical monitor")
	}

	primary := 0
	var union imageRectAccumulator
	for _, item := range list.items {
		if item.display.ID == "" || item.display.Width <= 0 || item.display.Height <= 0 {
			t.Fatalf("invalid monitor descriptor: %+v", item.display)
		}
		if item.display.Primary {
			primary++
		}
		rect := image.Rect(item.display.X, item.display.Y, item.display.X+item.display.Width, item.display.Y+item.display.Height)
		union.add(rect)
		t.Logf("monitor id=%q primary=%v bounds=%+v dpi=%dx%d scale=%.3fx%.3f",
			item.display.ID, item.display.Primary, item.display.Bounds, item.dpiX, item.dpiY,
			float64(item.dpiX)/96.0, float64(item.dpiY)/96.0)
	}
	if primary != 1 {
		t.Fatalf("primary monitor count=%d want 1", primary)
	}
	if union.rect != virtual {
		t.Fatalf("monitor union=%v virtual desktop=%v", union.rect, virtual)
	}

	after, afterErr := desktop.ActiveWindow(ctx)
	if beforeErr == nil && afterErr == nil && before.WindowID != after.WindowID {
		t.Fatalf("read-only display diagnostic changed foreground window: before=%q after=%q", before.WindowID, after.WindowID)
	}
	t.Logf("monitors=%d virtual=%v foreground_unchanged=%v", len(list.items), virtual,
		beforeErr != nil || afterErr != nil || before.WindowID == after.WindowID)
}

type imageRectAccumulator struct {
	rect image.Rectangle
	set  bool
}

func (a *imageRectAccumulator) add(rect image.Rectangle) {
	if !a.set {
		a.rect = rect
		a.set = true
		return
	}
	a.rect = a.rect.Union(rect)
}
