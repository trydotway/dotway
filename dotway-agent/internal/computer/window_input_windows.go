package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"time"
	"unsafe"
)

var (
	childWindowAt  = user32.NewProc("ChildWindowFromPointEx")
	screenToClient = user32.NewProc("ScreenToClient")
	lockForeground = user32.NewProc("LockSetForegroundWindow")
	lastPopup      = user32.NewProc("GetLastActivePopup")
)

const (
	wmMouseMove   = 0x0200
	wmLeftDown    = 0x0201
	wmLeftUp      = 0x0202
	wmLeftDouble  = 0x0203
	wmMouseWheel  = 0x020A
	wmMouseHWheel = 0x020E
	mkLeft        = 0x0001
	skipUnusable  = 0x1 | 0x2 | 0x4 // CWP_SKIPINVISIBLE, SKIPDISABLED, SKIPTRANSPARENT
	strokeStep    = 8 * time.Millisecond
	pressTime     = 120 * time.Millisecond
	maxChildDepth = 24
)

var _ WindowFinder = winDesktop{}

// windowsHandleOf finds the handle behind a window ID, which never leaves the
// Agent. Only windows that a caller can list and activate are found.
func windowsHandleOf(id string) (uintptr, error) {
	var list topWindowList
	if ok, _, _ := enumWindows.Call(topWindowCallback, uintptr(unsafe.Pointer(&list))); ok == 0 && !list.truncated {
		return 0, ErrAppUnverifiable
	}
	for _, w := range list.items {
		if windowHandleID(w.hwnd, w.pid, w.tid) == id {
			return w.hwnd, nil
		}
	}
	return 0, fmt.Errorf("the window is closed: %w", ErrAppNotFound)
}

// workHandle is the window this call works in: the one named with
// WithWorkWindow, or a dialog it has opened, or else the one in front.
func workHandle(ctx context.Context) (uintptr, error) {
	id := WorkWindow(ctx)
	if id == "" {
		hwnd, _, _ := foregroundWindow.Call()
		return hwnd, nil
	}
	root, err := windowsHandleOf(id)
	if err != nil {
		return 0, err
	}
	if minimized, _, _ := isIconic.Call(root); minimized != 0 {
		return 0, fmt.Errorf("%w: it is minimized, so it shows nothing", ErrWorkWindow)
	}
	if popup, _, _ := lastPopup.Call(root); popup != 0 && popup != root {
		if visible, _, _ := isWindowVisible.Call(popup); visible != 0 {
			return popup, nil
		}
	}
	return root, nil
}

func (winDesktop) FindWindow(ctx context.Context, target AppTarget, title string) (Window, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return Window{}, err
	}
	defer end()
	var list topWindowList
	if ok, _, _ := enumWindows.Call(topWindowCallback, uintptr(unsafe.Pointer(&list))); ok == 0 && !list.truncated {
		return Window{}, ErrAppUnverifiable
	}
	var names []string
	if target.App != "" {
		names = executableNames(target.App)
	}
	found := Window{}
	for _, w := range list.items {
		fits := target.WindowID == "" || windowHandleID(w.hwnd, w.pid, w.tid) == target.WindowID
		if target.App != "" {
			fits = false
			for _, name := range names {
				fits = fits || w.path != "" && strings.EqualFold(filepathBase(w.path), name)
			}
		}
		if !fits {
			continue
		}
		window, err := describeWindowsWindow(w.hwnd, true)
		if err != nil || title != "" && !strings.Contains(strings.ToLower(window.Title), strings.ToLower(title)) {
			continue
		}
		if found.WindowID != "" {
			return Window{}, errWindowsMultipleMatches
		}
		found = window
	}
	if found.WindowID == "" {
		return found, ErrAppNotFound
	}
	return found, nil
}

func windowsClientPoint(hwnd uintptr, p image.Point) (image.Point, bool) {
	at := struct{ X, Y int32 }{int32(p.X), int32(p.Y)}
	ok, _, _ := screenToClient.Call(hwnd, uintptr(unsafe.Pointer(&at)))
	return image.Pt(int(at.X), int(at.Y)), ok != 0
}

func packPoint(p image.Point) uintptr {
	return uintptr(uint64(uint32(int32(p.X))) | uint64(uint32(int32(p.Y)))<<32)
}

func packWords(low, high int) uintptr {
	return uintptr(uint32(uint16(int16(low))) | uint32(uint16(int16(high)))<<16)
}

// windowsPartAt is the innermost window of root at p, whatever lies in front of
// root on the screen.
func windowsPartAt(root uintptr, p image.Point) (uintptr, error) {
	at := root
	for range maxChildDepth {
		client, ok := windowsClientPoint(at, p)
		if !ok {
			return 0, ErrWorkWindow
		}
		child, _, _ := childWindowAt.Call(at, packPoint(client), skipUnusable)
		if child == 0 || child == at {
			return at, nil
		}
		at = child
	}
	return 0, ErrWorkWindow
}

// keepFront asks Windows to refuse any program that wants to come to the front
// while a window is worked in behind. Browsers want to on every press. Windows
// refuses them by itself while a person types or clicks; then this call is
// refused too, and it is not needed.
func keepFront() (release func(), locked bool) {
	const lock, unlock = 1, 2
	ok, _, _ := lockForeground.Call(lock)
	return func() {
		if ok != 0 {
			lockForeground.Call(unlock)
		}
	}, ok != 0
}

var errWorkKeys = fmt.Errorf("%w: %w: keys always go to the window in front; press works here", ErrInputNotSent, ErrWorkWindow)

type workTarget struct {
	root, part uintptr
	window     Window
}

// workWindowAt gives the part of the work window that lies at p, with the same
// checks as WindowAt has for what lies under a click on the screen.
func workWindowAt(ctx context.Context, p image.Point) (workTarget, error) {
	target := workTarget{}
	root, err := workHandle(ctx)
	if err != nil {
		return target, err
	}
	current, err := describeWindowsWindow(root, false)
	if err != nil {
		return target, ErrUncontrollableWindow
	}
	if !current.Controllable {
		return target, Refused(current)
	}
	if !p.In(image.Rect(current.X, current.Y, current.X+current.Width, current.Y+current.Height)) {
		return target, ErrScopeDenied
	}
	part, err := windowsPartAt(root, p)
	if err != nil {
		return target, err
	}
	if part != root {
		child, err := describeWindowsWindow(part, false)
		if err != nil {
			return target, ErrUncontrollableWindow
		}
		if !child.Controllable {
			return target, Refused(child)
		}
		if child.ScopeID != current.ScopeID && !storeContent(root, part) {
			return target, ErrScopeDenied
		}
	}
	return workTarget{root, part, current}, nil
}

// onTopAt tells whether the person sees the window root at p.
func onTopAt(ctx context.Context, root uintptr, p image.Point) bool {
	end, err := beginWindows(ctx)
	if err != nil {
		return false
	}
	defer end()
	hwnd, _, _ := windowFromPoint.Call(uintptr(uint64(uint32(p.X)) | uint64(uint32(p.Y))<<32))
	top, _, _ := getAncestor.Call(hwnd, 2) // GA_ROOT
	return top == root
}

func (t workTarget) post(message uint32, keys, place uintptr) error {
	if ok, _, err := goldenPostMessage.Call(t.part, uintptr(message), keys, place); ok == 0 {
		return winError("PostMessage", err)
	}
	return nil
}

func (t workTarget) pointer(message uint32, keys uintptr, p image.Point) error {
	at, ok := windowsClientPoint(t.part, p)
	if !ok {
		return ErrWorkWindow
	}
	return t.post(message, keys, packWords(at.X, at.Y))
}

// beginWork finds the target and checks the input like the last moment before
// native input. No error after it means that nothing was sent.
func beginWork(ctx context.Context, p image.Point) (workTarget, func(), error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return workTarget{}, nil, err
	}
	target, err := workWindowAt(ctx, p)
	if err == nil {
		err = checkInput(ctx, &p)
	}
	if err != nil {
		end()
		return target, nil, fmt.Errorf("%w: %w", ErrInputNotSent, err)
	}
	release, _ := keepFront()
	return target, func() { release(); end() }, nil
}

func strokeWork(ctx context.Context, points []image.Point) (result error) {
	target, end, err := beginWork(ctx, points[0])
	if err != nil {
		return err
	}
	defer end()
	showPointer(ctx, target.root, points[0], pointerPresses)
	if err := errors.Join(target.pointer(wmMouseMove, 0, points[0]), target.pointer(wmLeftDown, mkLeft, points[0])); err != nil {
		showPointer(ctx, target.root, points[0], pointerLifts)
		return err
	}
	last := points[0]
	defer func() {
		result = errors.Join(result, target.pointer(wmLeftUp, 0, last))
		showPointer(ctx, target.root, last, pointerLifts)
		_ = wait(context.WithoutCancel(ctx), pressTime)
	}()
	for _, p := range points[1:] {
		if err := wait(ctx, strokeStep); err != nil {
			return err
		}
		if err := checkInput(ctx, &p); err != nil {
			return err
		}
		if err := target.pointer(wmMouseMove, mkLeft, p); err != nil {
			return err
		}
		showPointer(ctx, target.root, p, pointerMoves)
		last = p
	}
	return nil
}

func clickWork(ctx context.Context, p image.Point, button string, count int, modifiers Modifier) error {
	if button != "left" || count > 2 || modifiers != 0 {
		return fmt.Errorf("%w: %w: only a left click or double click", ErrInputNotSent, ErrWorkWindow)
	}
	target, end, err := beginWork(ctx, p)
	if err != nil {
		return err
	}
	defer end()
	showPointer(ctx, target.root, p, pointerClicks)
	if err := target.pointer(wmMouseMove, 0, p); err != nil {
		return fmt.Errorf("%w: %w", ErrInputNotSent, err)
	}
	for i := range count {
		down := uint32(wmLeftDown)
		if i == 1 {
			down = wmLeftDouble
		}
		if err := errors.Join(target.pointer(down, mkLeft, p), target.pointer(wmLeftUp, 0, p)); err != nil {
			return err
		}
	}
	return wait(ctx, pressTime) // the program reads the message, then wants the front
}

func scrollWork(ctx context.Context, p image.Point, dx, dy int) error {
	target, end, err := beginWork(ctx, p)
	if err != nil {
		return err
	}
	defer end()
	showPointer(ctx, target.root, p, pointerMoves)
	place := packWords(p.X, p.Y) // the wheel counts in screen pixels
	for message, steps := range map[uint32]int{wmMouseWheel: dy, wmMouseHWheel: dx} {
		for ; steps != 0; steps -= sign(steps) {
			if err := target.post(message, packWords(0, 120*sign(steps)), place); err != nil {
				return err
			}
		}
	}
	return nil
}

func sign(n int) int {
	if n < 0 {
		return -1
	}
	return 1
}
