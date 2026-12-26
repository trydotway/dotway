package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	isZoomed    = user32.NewProc("IsZoomed")
	sendTimeout = user32.NewProc("SendMessageTimeoutW")
)

const (
	placeFlags      = 0x4 | 0x10 // SWP_NOZORDER, SWP_NOACTIVATE
	showNoActivate  = 4
	showMaximized   = 3
	hitTitleBar     = 2 // HTCAPTION
	guiInMoveSize   = 0x2
	placePatience   = 1500 * time.Millisecond
	dragStartsLimit = 400 * time.Millisecond
)

var _ WindowPlacer = winDesktop{}

// windowsWorkArea is the part of a display that programs may use.
func windowsWorkArea(id string) (area image.Rectangle, found bool) {
	for _, m := range windowsMonitors() {
		if windows.UTF16ToString(m.device[:]) == id {
			return m.work.image(), true
		}
	}
	return image.Rectangle{}, false
}

func windowsMonitors() []monitorInfo {
	list := new(monitorInfos)
	enumMonitors.Call(0, 0, monitorInfoCallback, uintptr(unsafe.Pointer(list)))
	return list.items
}

type monitorInfos struct{ items []monitorInfo }

var monitorInfoCallback = windows.NewCallback(func(monitor, _, _ uintptr, list *monitorInfos) uintptr {
	info := monitorInfo{}
	info.size = uint32(unsafe.Sizeof(info))
	if ok, _, _ := getMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info))); ok != 0 {
		list.items = append(list.items, info)
	}
	return 1
})

func windowsMonitorOf(hwnd uintptr) (monitorInfo, bool) {
	info := monitorInfo{}
	info.size = uint32(unsafe.Sizeof(info))
	monitor, _, _ := goldenMonitorFromWindow.Call(hwnd, 2) // MONITOR_DEFAULTTONEAREST
	ok, _, _ := getMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info)))
	return info, ok != 0
}

// ownWindow finds the handle of w and checks that it may be controlled.
func ownWindow(w Window) (uintptr, Window, error) {
	hwnd, err := windowsHandleOf(w.WindowID)
	if err != nil {
		return 0, Window{}, err
	}
	now, err := describeWindowsWindow(hwnd, false)
	switch {
	case err != nil:
		return 0, now, ErrUncontrollableWindow
	case !now.Controllable:
		return 0, now, Refused(now)
	case now.ShellSurface || now.ScopeID != w.ScopeID:
		return 0, now, ErrScopeDenied
	}
	return hwnd, now, nil
}

func (winDesktop) PlaceWindow(ctx context.Context, w Window, display Display, at, size *image.Point) (Window, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return Window{}, err
	}
	defer end()
	notSent := func(err error) (Window, error) { return Window{}, fmt.Errorf("%w: %w", ErrInputNotSent, err) }
	hwnd, _, err := ownWindow(w)
	if err != nil {
		return notSent(err)
	}
	if minimized, _, _ := isIconic.Call(hwnd); minimized != 0 {
		return notSent(errors.New("the window is minimized; open it first"))
	}
	area, ok := windowsWorkArea(display.ID)
	from, known := windowsMonitorOf(hwnd)
	if !ok || !known {
		return notSent(errors.New("the display is not there any more"))
	}
	if err := checkInitialInput(ctx, nil); err != nil {
		return Window{}, err
	}
	release, _ := keepFront()
	defer release()
	maximized, _, _ := isZoomed.Call(hwnd)
	if maximized != 0 {
		showWindow.Call(hwnd, showNoActivate)
	}
	place := func(r image.Rectangle) error {
		ok, _, err := goldenSetWindowPos.Call(hwnd, 0, uintptr(r.Min.X), uintptr(r.Min.Y), uintptr(r.Dx()), uintptr(r.Dy()), placeFlags)
		if ok == 0 {
			return winError("SetWindowPos", err)
		}
		return nil
	}
	want := placedRect(goldenBounds(hwnd), from.work.image(), area, at, size)
	if err := place(want); err != nil {
		return Window{}, err
	}
	// A program of a display with another scale changes its size by itself now.
	settled, err := settledBounds(ctx, hwnd)
	if err != nil {
		return Window{}, err
	}
	if again := placedRect(settled, area, area, &want.Min, size); again != settled {
		if err := place(again); err != nil {
			return Window{}, err
		}
		if settled, err = settledBounds(ctx, hwnd); err != nil {
			return Window{}, err
		}
	}
	if maximized != 0 && at == nil && size == nil {
		showWindow.Call(hwnd, showMaximized)
		if settled, err = settledBounds(ctx, hwnd); err != nil {
			return Window{}, err
		}
	}
	moved, err := describeWindowsWindow(hwnd, true)
	if err != nil {
		return Window{}, err
	}
	if !mostlyOn(settled, image.Rect(display.X, display.Y, display.X+display.Width, display.Y+display.Height)) {
		return moved, errors.New("the program did not let its window move there")
	}
	return moved, nil
}

// settledBounds waits until a window has its final place.
func settledBounds(ctx context.Context, hwnd uintptr) (image.Rectangle, error) {
	last, same := goldenBounds(hwnd), 0
	for deadline := time.Now().Add(placePatience); time.Now().Before(deadline) && same < 3; {
		if err := wait(ctx, 40*time.Millisecond); err != nil {
			return last, err
		}
		now := goldenBounds(hwnd)
		if now == last {
			same++
		} else {
			last, same = now, 0
		}
	}
	if last.Empty() {
		return last, ErrWindowChanging
	}
	return last, nil
}

// windowMoving is Windows' own word that the pointer moves exactly this window.
// The button is then captured, so no other program sees the drag.
func windowMoving(hwnd uintptr) bool {
	// 0 asks for the thread of the window in front, which this one is. A console
	// names the thread of its program as its own, and that one moves nothing.
	info := guiThreadInfo{size: uint32(unsafe.Sizeof(guiThreadInfo{}))}
	ok, _, _ := getGUIThreadInfo.Call(0, uintptr(unsafe.Pointer(&info)))
	return ok != 0 && info.flags&guiInMoveSize != 0 && info.moveSize == hwnd
}

func (winDesktop) DragWindow(ctx context.Context, w Window, points []image.Point) (result error) {
	if len(points) < 2 || len(points) > 64 {
		return errors.New("a drag has 2 to 64 points")
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return err
	}
	defer end()
	notSent := func(err error) error { return fmt.Errorf("%w: %w", ErrInputNotSent, err) }
	if WorkWindow(ctx) != "" {
		return notSent(ErrWorkWindow)
	}
	hwnd, _, err := ownWindow(w)
	if err != nil {
		return notSent(err)
	}
	for _, p := range points {
		if !p.In(virtualWindowsBounds()) {
			return notSent(errors.New("the drag leaves the desktop"))
		}
	}
	start := points[0]
	var hit uintptr
	const abortIfHung = 0x2
	if ok, _, _ := sendTimeout.Call(hwnd, goldenWM_NCHITTEST, 0, packWords(start.X, start.Y), abortIfHung, 300, uintptr(unsafe.Pointer(&hit))); ok == 0 || hit != hitTitleBar {
		return notSent(ErrNotTitleBar)
	}
	if err := checkInitialInput(ctx, &start); err != nil {
		return err
	}
	if ok, _, err := setCursor.Call(uintptr(start.X), uintptr(start.Y)); ok == 0 {
		return winError("SetCursorPos", err)
	}
	if err := checkWindowsClick(ctx, start); err != nil {
		return err
	}
	showPointer(ctx, hwnd, start, pointerPresses)
	at := start
	defer func() { showPointer(ctx, hwnd, at, pointerLifts) }()
	if err := submitWindows([]winInput{{union: mouseInput{flags: 2}}}); err != nil {
		return err
	}
	move := func(p image.Point) error {
		if ok, _, err := setCursor.Call(uintptr(p.X), uintptr(p.Y)); ok == 0 {
			return winError("SetCursorPos", err)
		}
		at = p
		showPointer(ctx, hwnd, p, pointerMoves)
		return wait(ctx, 12*time.Millisecond)
	}
	defer func() {
		_ = wait(context.WithoutCancel(ctx), dragHold)
		if err := submitWindows([]winInput{{union: mouseInput{flags: 4}}}); result == nil {
			result = err
		}
		if result == nil {
			_, result = settledBounds(ctx, hwnd)
		}
	}()
	// First a few pixels inside the title bar, until Windows moves the window.
	for deadline := time.Now().Add(dragStartsLimit); !windowMoving(hwnd); {
		if time.Now().After(deadline) {
			return errors.New("the window did not follow the pointer, so the drag ended where it began; use move_window")
		}
		step := image.Pt(4, 0)
		if at != start {
			step = image.Pt(-4, 0)
		}
		if err := errors.Join(ctx.Err(), move(at.Add(step))); err != nil {
			return err
		}
	}
	for _, p := range points[1:] {
		// The window itself is under way, so its bounds change. What has to stay
		// true is that Windows still moves it and that it may be controlled.
		if err := ctx.Err(); err != nil {
			return err
		}
		if !windowMoving(hwnd) {
			return errors.New("the drag ended early, perhaps by a key or a click of the person")
		}
		if now, err := describeWindowsWindow(hwnd, false); err != nil || !now.Controllable || now.ScopeID != w.ScopeID {
			return ErrScopeDenied
		}
		if err := move(p); err != nil {
			return err
		}
	}
	return nil
}
