//go:build windows

package computer

import (
	"context"
	"errors"
	"image"
	"os"
	"testing"
	"time"
	"unsafe"
)

const nativeGoldenControlMode = "DOTWAY_NATIVE_GOLDEN_CONTROL_QA"

func TestWindowsGoldenLeaseClosedBeforeReadyDoesNotCreateWindows(t *testing.T) {
	lease := &windowsGoldenLease{stop: make(chan struct{}), done: make(chan struct{})}
	lease.closed.Store(true)
	ready := make(chan error, 1)
	go lease.run(t.Context(), nil, ready)
	select {
	case err := <-ready:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("early-closed lease reported %v, want context canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("early-closed Golden Control lease did not report readiness failure")
	}
	select {
	case <-lease.done:
	case <-time.After(time.Second):
		t.Fatal("early-closed Golden Control lease did not exit")
	}
	if len(lease.windows) != 0 {
		t.Fatalf("early-closed Golden Control lease created %d native windows", len(lease.windows))
	}
}

// TestNativeWindowsGoldenControlOverlay is intentionally opt-in and uses only
// the existing synthetic fixture window. It sends no keyboard/mouse input.
// The test proves the native overlay is visible before BeginControl returns,
// cannot take foreground focus, keeps a recordable STOP target,
// supports drag, receives the emergency-stop message and cleans up every
// native HWND. Visual pixel acceptance remains a separate human/native gate.
func TestNativeWindowsGoldenControlOverlay(t *testing.T) {
	if os.Getenv(nativeGoldenControlMode) != "1" {
		t.Skip("set DOTWAY_NATIVE_GOLDEN_CONTROL_QA=1 with the normal consented native fixture lease")
	}
	if os.Getenv(fixtureMode) != "consented" {
		t.Fatal("Golden Control fixture requires DOTWAY_NATIVE_FIXTURE_MODE=consented")
	}
	if _, _, err := nativeFixturePreflight(t.Context(), "consented"); err != nil {
		t.Fatal(err)
	}

	title := "Dotway Golden Control fixture"
	child := startNativeChild(t, title)
	ready := child.next(t, "ready")
	desktop := winDesktop{}
	waitNativeForeground(t, desktop, title, ready.Window)
	before, _, _ := foregroundWindow.Call()
	if before == 0 {
		t.Fatal("synthetic fixture has no foreground window")
	}

	for i := 0; i < 11; i++ {
		if current, _, _ := foregroundWindow.Call(); current != before {
			t.Fatal("fixture lost foreground")
		}
		hold := 25 * time.Millisecond
		mode := ControlObserving
		if i == 10 { // End the fixture with STOP.
			hold = 5 * time.Second
			mode = ControlControlling
		}
		checkGoldenCycle(t, desktop, before, mode, hold, ready, title)
	}
}

func checkGoldenCycle(t *testing.T, desktop winDesktop, before uintptr, mode ControlMode, hold time.Duration, ready nativeEvent, title string) {
	t.Helper()
	target, err := goldenForeground(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	displays, err := selectedGoldenDisplays(t.Context(), desktop, target)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := desktop.BeginControl(context.Background(), ControlIndicatorRequest{Mode: mode})
	if err != nil {
		t.Fatal(err)
	}
	lease, ok := raw.(*windowsGoldenLease)
	if !ok {
		t.Fatalf("unexpected Golden Control lease %T", raw)
	}
	closed := false
	defer func() {
		if !closed {
			_ = lease.Close()
		}
	}()

	lease.mu.Lock()
	windowsList := append([]uintptr(nil), lease.windows...)
	chips := windowsList
	hotkeyRegistered := lease.hotkeyRegistered
	lease.mu.Unlock()
	if len(chips) == 0 || len(chips) != len(displays) {
		t.Fatalf("need one floating window per display: %d", len(chips))
	}
	for i, hwnd := range chips {
		raw, ok := goldenStates.Load(hwnd)
		if !ok {
			t.Fatal("missing badge registration")
		}
		g := raw.(*goldenWindowState).layout
		if g.monitor != displays[i].Bounds.rectangle() || !g.chip.In(g.monitor) {
			t.Fatal("badge outside active monitor")
		}
	}
	for _, hwnd := range chips {
		style, _, _ := getWindowLongPtr.Call(hwnd, ^uintptr(19))
		required := uintptr(goldenWS_EX_TOPMOST | goldenWS_EX_TOOLWINDOW | goldenWS_EX_NOACTIVATE | goldenWS_EX_LAYERED)
		if style&required != required || style&goldenWS_EX_TRANSPARENT != 0 {
			t.Fatalf("chip HWND %#x exstyle=%#x", hwnd, style)
		}
		var affinity uint32
		if result, _, _ := goldenGetDisplayAffinity.Call(hwnd, uintptr(unsafe.Pointer(&affinity))); result != 0 && affinity != 0 {
			t.Fatalf("chip HWND %#x display affinity=%#x", hwnd, affinity)
		}
	}
	if after, _, _ := foregroundWindow.Call(); after != before {
		t.Fatalf("Golden Control stole foreground focus: before=%#x after=%#x", before, after)
	}
	if !hotkeyRegistered {
		t.Log("emergency hotkey registration collided; STOP button remains available and the collision is recorded")
	}

	if mode == ControlControlling {
		// Reuse the same HWNDs, then exercise the real private compositor.
		for _, next := range []ControlMode{ControlStandby, ControlObserving, ControlStandby, ControlControlling} {
			if !lease.PresentationCurrent(t.Context()) || !lease.Follow(t.Context()) {
				t.Fatal("fixture identity changed")
			}
			if err := lease.Present(t.Context(), next); err != nil {
				t.Fatal(err)
			}
			for _, hwnd := range windowsList {
				if visible, _, _ := goldenVisible.Call(hwnd); visible == 0 {
					t.Fatal("overlay disappeared during mode change")
				}
			}
		}
		checkFixtureForeground(t, desktop, title, ready.Window)
		target, err := desktop.ActiveWindow(t.Context())
		if err != nil || target.Title != title || target.Bounds != ready.Window || !target.Controllable {
			t.Fatal("unverified fixture window")
		}
		patch := ready.Region.rectangle()
		for _, r := range []image.Rectangle{ready.Window.rectangle(), patch} {
			checkFixtureForeground(t, desktop, title, ready.Window)
			img, err := desktop.CaptureScoped(t.Context(), r, func(w Window) bool {
				return w.WindowID == target.WindowID && w.ScopeID == target.ScopeID && w.PID == target.PID && w.Controllable
			})
			if err != nil {
				t.Fatal(err)
			}
			checkFixtureColor(t, img, patch.Min.Add(patch.Size().Div(2)).Sub(r.Min))
		}
	}
	end, err := beginWindows(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	for _, hwnd := range chips {
		raw, _ := goldenStates.Load(hwnd)
		if b := goldenBounds(hwnd); b != raw.(*goldenWindowState).layout.chip {
			t.Fatalf("wrong physical chip bounds %v", b)
		}
	}
	time.Sleep(hold)
	if mode == ControlControlling {
		raw, _ := goldenStates.Load(chips[0])
		stop := raw.(*goldenWindowState).layout.stop
		target := stop.Min.Add(stop.Size().Div(2))
		if posted, _, callErr := goldenPostMessage.Call(chips[0], goldenWM_LBUTTONDOWN, 1, uintptr(target.X|target.Y<<16)); posted == 0 {
			t.Fatalf("could not post emergency-stop message: %v", callErr)
		}
		select {
		case <-lease.Stopped():
		case <-time.After(750 * time.Millisecond):
			t.Fatal("native emergency stop was not acknowledged")
		}
		if after, _, _ := foregroundWindow.Call(); after != before {
			t.Fatalf("emergency stop changed foreground focus: before=%#x after=%#x", before, after)
		}
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true
	for _, hwnd := range windowsList {
		if exists, _, _ := goldenIsWindow.Call(hwnd); exists != 0 {
			t.Fatalf("Golden Control HWND %#x remained after close", hwnd)
		}
	}
}
