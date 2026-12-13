package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	printWindowDefault           = 0
	printWindowRenderFullContent = 2
)

var (
	windowFromPoint  = user32.NewProc("WindowFromPoint")
	getAncestor      = user32.NewProc("GetAncestor")
	printWindow      = user32.NewProc("PrintWindow")
	getAsyncKeyState = user32.NewProc("GetAsyncKeyState")
	getClassName     = user32.NewProc("GetClassNameW")
	captureScopeSlot = make(chan struct{}, 1)
)

func windowsScopeID(path string) string {
	return ScopeIdentity("windows", strings.ToLower(filepath.Clean(path)))
}

func windowsClassName(hwnd uintptr) string {
	var name [257]uint16
	n, _, _ := getClassName.Call(hwnd, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))
	if n == 0 || int(n) >= len(name) {
		return ""
	}
	return windows.UTF16ToString(name[:n])
}

// windowsExplorerScopeID is the scope of %SystemRoot%\explorer.exe, the only
// process whose taskbar and desktop windows count as shell surfaces.
func windowsExplorerScopeID() string {
	root, err := windows.GetSystemWindowsDirectory()
	if err != nil || root == "" {
		return ""
	}
	return windowsScopeID(filepath.Join(root, "explorer.exe"))
}

func windowHandleID(hwnd uintptr, pid uint32, tid uintptr) string {
	return windowIdentity("windows", fmt.Sprintf("%x:%x:%x", hwnd, pid, tid))
}

func describeWindowsWindow(hwnd uintptr, withTitle bool) (Window, error) {
	var bounds winRect
	if ok, _, _ := windowRect.Call(hwnd, uintptr(unsafe.Pointer(&bounds))); ok == 0 {
		return Window{}, ErrUncontrollableWindow
	}
	var pid uint32
	tid, _, _ := windowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if tid == 0 || pid == 0 {
		return Window{}, ErrUncontrollableWindow
	}
	w := Window{Bounds: BoundsOf(bounds.image()), WindowID: windowHandleID(hwnd, pid, tid), PID: int(pid)}
	var rootPID uint32
	if root, _, _ := getAncestor.Call(hwnd, 3); root != 0 { // GA_ROOTOWNER
		if rootTID, _, _ := windowThreadProcess.Call(root, uintptr(unsafe.Pointer(&rootPID))); rootTID != 0 {
			w.RootOwnerID = windowHandleID(root, rootPID, rootTID)
		}
	}
	if withTitle {
		var title [1024]uint16
		windowText.Call(hwnd, uintptr(unsafe.Pointer(&title[0])), uintptr(len(title)))
		w.Title = windows.UTF16ToString(title[:])
	}

	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return w, nil
	}
	defer windows.CloseHandle(process)
	path := windowsProcessPath(process)
	if path == "" {
		return w, nil
	}
	w.ProcessName = filepath.Base(path)
	w.ScopeID = windowsScopeID(path)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err == nil {
		defer token.Close()
		var elevated, size uint32
		err := windows.GetTokenInformation(token, windows.TokenElevation, (*byte)(unsafe.Pointer(&elevated)), 4, &size)
		w.Elevated = err == nil && elevated != 0
		w.Controllable = err == nil && size == 4 && !w.Elevated
	}
	// Never allow the control plane or Windows shell to become a scope.
	switch strings.ToLower(w.ProcessName) {
	case "dotway.exe", "dotway-agent.exe", "dotway-desktop.exe", "explorer.exe", "shellexperiencehost.exe", "startmenuexperiencehost.exe":
		w.Controllable = false
	}
	if pid == uint32(windows.GetCurrentProcessId()) {
		w.Controllable = false
	}
	return w, nil
}

func windowsProcessPath(process windows.Handle) string {
	var buf [32768]uint16
	size := uint32(len(buf))
	if windows.QueryFullProcessImageName(process, 0, &buf[0], &size) != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

func (winDesktop) WindowAt(ctx context.Context, p image.Point) (Window, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return Window{}, err
	}
	defer end()
	point := uint64(uint32(p.X)) | uint64(uint32(p.Y))<<32
	hwnd, _, _ := windowFromPoint.Call(uintptr(point))
	if hwnd == 0 {
		return Window{}, ErrScopeDenied
	}
	// Resolve a child as well as the top-level HWND. Cross-process children
	// cannot inherit approval from a parent application.
	child, err := describeWindowsWindow(hwnd, false)
	if err != nil || !child.Controllable {
		return Window{}, ErrUncontrollableWindow
	}
	root, _, _ := getAncestor.Call(hwnd, 2) // GA_ROOT
	if root == hwnd {
		return child, nil
	}
	top, err := describeWindowsWindow(root, false)
	if err != nil || top.ScopeID != child.ScopeID {
		return Window{}, ErrScopeDenied
	}
	return top, nil
}

type windowsScopeLayer struct {
	hwnd   uintptr
	window Window
}

type windowsScopeLayers struct {
	items []windowsScopeLayer
	err   error
}

var scopeLayerCallback = windows.NewCallback(func(hwnd uintptr, list *windowsScopeLayers) uintptr {
	visible, _, _ := isWindowVisible.Call(hwnd)
	minimized, _, _ := isIconic.Call(hwnd)
	if visible == 0 || minimized != 0 {
		return 1
	}
	if len(list.items) >= 384 {
		list.err = errors.New("window stack exceeds capture limit")
		return 0
	}
	w, err := describeWindowsWindow(hwnd, false)
	if err != nil {
		list.err = err
		return 0
	}
	list.items = append(list.items, windowsScopeLayer{hwnd, w})
	return 1
})

func windowsStack() ([]windowsScopeLayer, error) {
	var list windowsScopeLayers
	if ok, _, err := enumWindows.Call(scopeLayerCallback, uintptr(unsafe.Pointer(&list))); ok == 0 && list.err == nil {
		return nil, winError("EnumWindows", err)
	}
	return list.items, list.err
}

func sameWindowsStack(a, b []windowsScopeLayer) bool {
	if len(a) != len(b) {
		return false
	}
	for i, layer := range a {
		if layer != b[i] {
			return false
		}
	}
	return true
}

type windowsScopeFrame struct {
	image image.Image
	err   error
}

func (winDesktop) CaptureScoped(ctx context.Context, region image.Rectangle, allow func(Window) bool) (image.Image, error) {
	// PrintWindow is synchronous and the rendering application can hang.
	// Keep at most one render in flight and bound the caller's wait.
	parent := ctx
	ctx, cancel := context.WithTimeout(parent, scopedCaptureBound)
	defer cancel()
	select {
	case captureScopeSlot <- struct{}{}:
	case <-ctx.Done():
		return nil, scopedCaptureTimeout(parent, ctx)
	}
	result := make(chan windowsScopeFrame, 1)
	go func() {
		defer func() { <-captureScopeSlot }()
		img, err := captureScopedWindows(ctx, region, allow)
		result <- windowsScopeFrame{img, err}
	}()
	select {
	case frame := <-result:
		if frame.err != nil && errors.Is(frame.err, context.DeadlineExceeded) {
			if err := scopedCaptureTimeout(parent, ctx); err != nil {
				return nil, err
			}
		}
		return frame.image, frame.err
	case <-ctx.Done():
		return nil, scopedCaptureTimeout(parent, ctx)
	}
}

func captureScopedWindows(ctx context.Context, region image.Rectangle, allow func(Window) bool) (image.Image, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return nil, err
	}
	defer end()
	if region.Empty() || !region.In(virtualWindowsBounds()) || int64(region.Dx())*int64(region.Dy()) > MaxCapturePixels {
		return nil, errors.New("capture region is outside supported desktop bounds")
	}
	before, err := windowsStack()
	if err != nil {
		return nil, err
	}
	layers := make([]scopeLayer, 0, len(before))
	var rendered []Window
	var covers []image.Rectangle
	totalPixels := int64(region.Dx()) * int64(region.Dy())
	explorer := ""
	if shellSurfacesVisible(ctx) {
		explorer = windowsExplorerScopeID()
	}
	for _, item := range before {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		w := item.window
		rect := image.Rect(w.X, w.Y, w.X+w.Width, w.Y+w.Height)
		if !rect.Overlaps(region) || scopeLayerHidden(rect, region, covers) {
			continue
		}
		covers = append(covers, rect.Intersect(region))
		layer := scopeLayer{rect: rect}
		pixels := int64(rect.Dx()) * int64(rect.Dy())
		if w.Controllable && allow(w) && pixels <= int64(MaxCapturePixels)-totalPixels {
			totalPixels += pixels
			layer.pixels, err = captureScopedWindowsLayer(ctx, item, rect)
			rendered = append(rendered, w)
			if err != nil {
				return nil, err
			}
		} else if explorer != "" && pixels <= int64(MaxCapturePixels)-totalPixels &&
			windowsShellSurface(windowsClassName(item.hwnd), w, explorer) {
			// Owner-enabled shell surface: render the Explorer window alone.
			// It stays uncontrollable; a render failure keeps it masked.
			totalPixels += pixels
			layer.pixels, err = printScopedWindow(item, rect)
			if err != nil {
				if errors.Is(err, ErrWindowChanging) {
					return nil, err
				}
				layer.pixels = nil
			}
		}
		layers = append(layers, layer)
	}
	after, err := windowsStack()
	if err != nil {
		return nil, err
	}
	if !sameWindowsStack(before, after) {
		return nil, fmt.Errorf("%w: window stack changed during scoped capture; observe again", ErrWindowChanging)
	}
	// Revoked layers cannot be returned, even if a render completed first.
	for _, w := range rendered {
		if !allow(w) {
			return nil, ErrScopeDenied
		}
	}
	return compositeScoped(region, layers), ctx.Err()
}

func captureScopedWindowsLayer(ctx context.Context, item windowsScopeLayer, rect image.Rectangle) (image.Image, error) {
	if wgcEnabled() {
		if img, err := captureScopedWindowWGC(ctx, item, rect); err == nil {
			return img, nil
		} else if !errors.Is(err, ErrUnavailable) {
			return nil, err
		}
	}
	return printScopedWindow(item, rect)
}

func printScopedWindow(item windowsScopeLayer, rect image.Rectangle) (image.Image, error) {
	return printScopedWindowFlags(item, rect, printWindowRenderFullContent)
}

func printScopedWindowFlags(item windowsScopeLayer, rect image.Rectangle, flags uintptr) (image.Image, error) {
	dc, _, err := createMemDC.Call(0)
	if dc == 0 {
		return nil, winError("CreateCompatibleDC", err)
	}
	defer deleteDC.Call(dc)
	info := bitmapHeader{width: int32(rect.Dx()), height: -int32(rect.Dy()), planes: 1, bits: 32}
	info.size = uint32(unsafe.Sizeof(info))
	var pixels *byte
	bitmap, _, err := createDIB.Call(dc, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&pixels)), 0, 0)
	if bitmap == 0 || pixels == nil {
		return nil, winError("CreateDIBSection", err)
	}
	defer deleteGDIObject.Call(bitmap)
	previous, _, err := selectObject.Call(dc, bitmap)
	if previous == 0 || previous == ^uintptr(0) {
		return nil, winError("SelectObject", err)
	}
	defer selectObject.Call(dc, previous)
	src := unsafe.Slice(pixels, rect.Dx()*rect.Dy()*4)
	clear(src)
	children := foreignChildList{pid: item.window.PID}
	enumChildWindows.Call(item.hwnd, foreignChildCallback, uintptr(unsafe.Pointer(&children)))
	if children.unknown {
		return nil, ErrUncontrollableWindow
	}
	// Render only this HWND into a private DIB. Never read desktop pixels.
	ok, _, err := printWindow.Call(item.hwnd, dc, flags)
	if ok == 0 {
		return nil, winError("PrintWindow", err)
	}
	flushGDI.Call()
	current, err := describeWindowsWindow(item.hwnd, false)
	if err != nil || current != item.window {
		return nil, fmt.Errorf("%w: window identity changed during scoped capture", ErrWindowChanging)
	}
	out := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	for i := 0; i < len(src); i += 4 {
		out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] = src[i+2], src[i+1], src[i], 255
	}
	after := foreignChildList{pid: item.window.PID}
	enumChildWindows.Call(item.hwnd, foreignChildCallback, uintptr(unsafe.Pointer(&after)))
	if after.unknown {
		return nil, ErrUncontrollableWindow
	}
	mask := image.NewUniform(color.Black)
	for _, child := range append(children.bounds, after.bounds...) {
		draw.Draw(out, child.Intersect(rect).Sub(rect.Min), mask, image.Point{}, draw.Src)
	}
	return out, nil
}

var (
	getCursorPosition = user32.NewProc("GetCursorPos")
	getGUIThreadInfo  = user32.NewProc("GetGUIThreadInfo")
	enumChildWindows  = user32.NewProc("EnumChildWindows")
)

type foreignChildList struct {
	pid     int
	bounds  []image.Rectangle
	unknown bool
}

var foreignChildCallback = windows.NewCallback(func(hwnd uintptr, list *foreignChildList) uintptr {
	if visible, _, _ := isWindowVisible.Call(hwnd); visible == 0 {
		return 1
	}
	var pid uint32
	if tid, _, _ := windowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid))); tid == 0 {
		list.unknown = true
		return 0
	}
	if int(pid) == list.pid {
		return 1
	}
	var bounds winRect
	if ok, _, _ := windowRect.Call(hwnd, uintptr(unsafe.Pointer(&bounds))); ok == 0 || len(list.bounds) >= 128 {
		list.unknown = true
		return 0
	}
	list.bounds = append(list.bounds, bounds.image())
	return 1
})

type guiThreadInfo struct {
	size, flags                                        uint32
	active, focus, capture, menuOwner, moveSize, caret uintptr
	caretRect                                          winRect
}

func checkWindowsKeyboard(ctx context.Context, sent bool) error {
	check := func() error {
		if err := checkInput(ctx, nil); err != nil {
			return err
		}
		if ctx.Value(inputCheckKey{}) == nil {
			return nil
		}
		info := guiThreadInfo{size: uint32(unsafe.Sizeof(guiThreadInfo{}))}
		if ok, _, _ := getGUIThreadInfo.Call(0, uintptr(unsafe.Pointer(&info))); ok == 0 || info.active == 0 {
			return ErrUncontrollableWindow
		}
		if info.focus == 0 || info.focus == info.active {
			return nil
		}
		active, err := describeWindowsWindow(info.active, false)
		if err != nil {
			return ErrUncontrollableWindow
		}
		focus, err := describeWindowsWindow(info.focus, false)
		if err != nil || !focus.Controllable || focus.ScopeID != active.ScopeID {
			return ErrScopeDenied
		}
		// Validate the target window again after resolving child identity.
		return checkInput(ctx, nil)
	}
	if err := check(); err != nil {
		if !sent {
			return fmt.Errorf("%w: %w", ErrInputNotSent, err)
		}
		return err
	}
	return nil
}

func checkWindowsClick(ctx context.Context, point image.Point) error {
	if err := checkInput(ctx, &point); err != nil {
		return err
	}
	if ctx.Value(inputCheckKey{}) == nil {
		return nil
	}
	var cursor struct{ X, Y int32 }
	if ok, _, _ := getCursorPosition.Call(uintptr(unsafe.Pointer(&cursor))); ok == 0 ||
		point != image.Pt(int(cursor.X), int(cursor.Y)) {
		return ErrScopeDenied
	}
	return nil
}
