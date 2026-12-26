package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// winDesktop exposes the bounded Windows UI Automation reader only as a
// read-only semantic capability. SemanticInvoker is intentionally not embedded:
// native semantic effects remain disabled until T902 is independently qualified
// (uiaInvokeEnabled; a consented native fixture may opt in).
type winDesktop struct{ windowsUIAReader }

func New() Backend {
	if uiaInvokeEnabled() {
		return winDesktopInvoke{}
	}
	return winDesktop{}
}

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")
	kernel = windows.NewLazySystemDLL("kernel32.dll")

	openInputDesktop          = user32.NewProc("OpenInputDesktop")
	closeDesktop              = user32.NewProc("CloseDesktop")
	getThreadDesktop          = user32.NewProc("GetThreadDesktop")
	userObjectInfo            = user32.NewProc("GetUserObjectInformationW")
	setThreadDPI              = user32.NewProc("SetThreadDpiAwarenessContext")
	threadID                  = kernel.NewProc("GetCurrentThreadId")
	getCurrentProcessID       = kernel.NewProc("GetCurrentProcessId")
	wtsActiveConsoleSessionID = kernel.NewProc("WTSGetActiveConsoleSessionId")
	processIDToSessionID      = kernel.NewProc("ProcessIdToSessionId")
	getSystemMetrics          = user32.NewProc("GetSystemMetrics")
	enumMonitors              = user32.NewProc("EnumDisplayMonitors")
	getMonitorInfo            = user32.NewProc("GetMonitorInfoW")
	foregroundWindow          = user32.NewProc("GetForegroundWindow")
	windowThreadProcess       = user32.NewProc("GetWindowThreadProcessId")
	windowText                = user32.NewProc("GetWindowTextW")
	windowRect                = user32.NewProc("GetWindowRect")
	setCursor                 = user32.NewProc("SetCursorPos")
	sendInput                 = user32.NewProc("SendInput")
	getDC                     = user32.NewProc("GetDC")
	releaseDC                 = user32.NewProc("ReleaseDC")
	createMemDC               = gdi32.NewProc("CreateCompatibleDC")
	deleteDC                  = gdi32.NewProc("DeleteDC")
	createDIB                 = gdi32.NewProc("CreateDIBSection")
	deleteGDIObject           = gdi32.NewProc("DeleteObject")
	selectObject              = gdi32.NewProc("SelectObject")
	stretchBlt                = gdi32.NewProc("StretchBlt")
	flushGDI                  = gdi32.NewProc("GdiFlush")
	setStretchMode            = gdi32.NewProc("SetStretchBltMode")
	setBrushOrg               = gdi32.NewProc("SetBrushOrgEx")
)

func winError(operation string, err error) error {
	if err == nil || errors.Is(err, syscall.Errno(0)) {
		return fmt.Errorf("%s failed in the current Windows session", operation)
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func desktopName(handle uintptr) string {
	var name [256]uint16
	var length uint32
	ok, _, _ := userObjectInfo.Call(handle, 2, uintptr(unsafe.Pointer(&name[0])), unsafe.Sizeof(name), uintptr(unsafe.Pointer(&length)))
	if ok == 0 {
		return ""
	}
	return windows.UTF16ToString(name[:])
}

func beginWindows(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	runtime.LockOSThread()
	fail := func() (func(), error) {
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("%w: the process must be in the interactive Windows desktop", ErrUnavailable)
	}
	pid, _, _ := getCurrentProcessID.Call()
	active, _, _ := wtsActiveConsoleSessionID.Call()
	var session uint32
	ok, _, _ := processIDToSessionID.Call(pid, uintptr(unsafe.Pointer(&session)))
	if ok == 0 || session == 0 || uintptr(session) != active {
		return fail()
	}

	tid, _, _ := threadID.Call()
	current, _, _ := getThreadDesktop.Call(tid)
	input, _, _ := openInputDesktop.Call(0, 0, 1) // DESKTOP_READOBJECTS
	if input == 0 {
		_, err := fail()
		return nil, errors.Join(err, ErrUncontrollableWindow)
	}
	defer closeDesktop.Call(input)
	if desktopName(input) != "Default" || desktopName(current) != "Default" {
		_, err := fail()
		return nil, errors.Join(err, ErrUncontrollableWindow)
	}
	if err := setThreadDPI.Find(); err != nil {
		return fail()
	}
	oldDPI, _, _ := setThreadDPI.Call(^uintptr(3)) // PER_MONITOR_AWARE_V2
	if oldDPI == 0 {
		return fail()
	}
	return func() {
		_, _, _ = setThreadDPI.Call(oldDPI)
		runtime.UnlockOSThread()
	}, nil
}

func (winDesktop) CheckCaptureSession(ctx context.Context) error {
	end, err := beginWindows(ctx)
	if err != nil {
		return err
	}
	defer end()
	return windowsCaptureSurfaceGuard()
}

func windowsCaptureSurfaceGuard() error {
	hwnd := frontWindow()
	if hwnd == 0 {
		return fmt.Errorf("%w: no active application window is available", ErrUnavailable)
	}
	var pid uint32
	windowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	path := processImagePath(pid)
	if path == "" {
		path = windowsProcessName(pid)
	}
	if windowsProtectedSurfaceProcess(filepathBase(path)) {
		return fmt.Errorf("%w: %w: Windows is locked or a protected authentication surface is active", ErrUnavailable, ErrProtectedSurface)
	}
	return nil
}

type winRect struct{ left, top, right, bottom int32 }

func (r winRect) image() image.Rectangle {
	return image.Rect(int(r.left), int(r.top), int(r.right), int(r.bottom))
}

func winMetric(index uintptr) int {
	r, _, _ := getSystemMetrics.Call(index)
	return int(int32(r))
}

func virtualWindowsBounds() image.Rectangle {
	x, y := winMetric(76), winMetric(77)
	return image.Rect(x, y, x+winMetric(78), y+winMetric(79))
}

type bitmapHeader struct {
	size                        uint32
	width, height               int32
	planes, bits                uint16
	compression, imageSize      uint32
	xppm, yppm                  int32
	colorsUsed, colorsImportant uint32
}

func (winDesktop) Capture(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	return captureWindows(ctx, region, false)
}

// CaptureNative copies the region 1:1 so callers can downscale with a quality
// filter instead of GDI stretching.
func (d winDesktop) CaptureNative(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	img, _, err := d.CaptureNativeReport(ctx, region)
	return img, err
}

// CaptureNativeReport prefers DXGI Desktop Duplication when it is enabled and
// reads exactly the same region through GDI when DXGI has no newer frame or
// cannot serve the region. displayFallbackReason lists the final failures.
func (winDesktop) CaptureNativeReport(ctx context.Context, region *image.Rectangle) (image.Image, NativeRouteReport, error) {
	report := NativeRouteReport{Backend: "gdi"}
	if dxgiCaptureEnabled() && dxgiRuntimeAvailable() {
		img, rect, err := captureWindowsDXGIDisplay(ctx, region)
		if err == nil {
			return img, NativeRouteReport{Backend: "dxgi_desktop_duplication"}, nil
		}
		reason, retry := displayFallbackReason(err)
		if !retry {
			return nil, NativeRouteReport{Backend: "dxgi_desktop_duplication"}, err
		}
		// GDI returns black for content that DXGI reports as protected.
		protected, protectedErr := windowsRegionCaptureProtected(ctx, rect)
		if protectedErr != nil {
			return nil, report, protectedErr
		}
		if protected {
			return nil, report, fmt.Errorf("%w: a visible window in the region withholds its pixels", ErrProtectedSurface)
		}
		report.FallbackReason = reason
		region = &rect
	}
	img, err := captureWindows(ctx, region, true)
	return img, report, err
}

func captureWindowsDXGIDisplay(ctx context.Context, region *image.Rectangle) (image.Image, image.Rectangle, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		// The console session, input desktop or DPI context is not usable:
		// release duplication sessions that belong to the previous state.
		resetDXGICaptureSessions()
		return nil, image.Rectangle{}, err
	}
	defer end()
	rect := virtualWindowsBounds()
	if region != nil {
		if !region.In(rect) {
			return nil, *region, errors.New("capture region is outside supported desktop bounds")
		}
		rect = *region
	}
	out, err := captureWindowsDXGI(ctx, rect)
	if err != nil {
		return nil, rect, err
	}
	return out, rect, nil
}

func captureWindows(ctx context.Context, region *image.Rectangle, native bool) (image.Image, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return nil, err
	}
	defer end()
	desktop := virtualWindowsBounds()
	rect := desktop
	if region != nil {
		rect = *region
	}
	if rect.Empty() || !rect.In(desktop) || int64(rect.Dx())*int64(rect.Dy()) > MaxCapturePixels {
		return nil, errors.New("capture region is outside supported desktop bounds")
	}
	tool, _ := ctx.Value(toolObservationKey{}).(bool)
	var badgeRects map[uintptr]image.Rectangle
	if tool {
		// The pointers of the agents stand still until the picture is done.
		agentPointers.still.RLock()
		defer agentPointers.still.RUnlock()
		// A badge that is just appearing or closing is left as it is.
		if badgeRects, err = toolBadgeBounds(rect); err != nil {
			badgeRects = nil
		}
	}
	dc, _, err := getDC.Call(0)
	if dc == 0 {
		return nil, winError("GetDC", err)
	}
	defer releaseDC.Call(0, dc)
	mem, _, err := createMemDC.Call(dc)
	if mem == 0 {
		return nil, winError("CreateCompatibleDC", err)
	}
	defer deleteDC.Call(mem)
	w, h := CaptureSize(rect)
	if native {
		w, h = rect.Dx(), rect.Dy()
	}
	info := bitmapHeader{width: int32(w), height: -int32(h), planes: 1, bits: 32}
	info.size = uint32(unsafe.Sizeof(info))
	var pixels *byte
	bmp, _, err := createDIB.Call(mem, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&pixels)), 0, 0)
	if bmp == 0 {
		return nil, winError("CreateDIBSection", err)
	}
	defer deleteGDIObject.Call(bmp)
	previous, _, err := selectObject.Call(mem, bmp)
	if previous == 0 || previous == ^uintptr(0) {
		return nil, winError("SelectObject", err)
	}
	defer selectObject.Call(mem, previous)
	if w != rect.Dx() || h != rect.Dy() {
		// The default BLACKONWHITE mode ANDs eliminated pixels and breaks glyphs.
		setStretchMode.Call(mem, 4) // HALFTONE
		setBrushOrg.Call(mem, 0, 0, 0)
	}
	ok, _, err := stretchBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), dc,
		uintptr(rect.Min.X), uintptr(rect.Min.Y), uintptr(rect.Dx()), uintptr(rect.Dy()), 0x40cc0020)
	if ok == 0 {
		return nil, winError("StretchBlt", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ok, _, err = flushGDI.Call()
	if ok == 0 || pixels == nil {
		return nil, winError("GdiFlush", err)
	}
	src := unsafe.Slice(pixels, w*h*4)
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	copyBGRAOpaque(out.Pix, src)
	if len(badgeRects) > 0 {
		if err := hideBadge(ctx, func(ctx context.Context) error {
			return replaceBadgePixels(ctx, out, rect, badgeRects)
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (winDesktop) ActiveWindow(ctx context.Context) (Window, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return Window{}, err
	}
	defer end()
	hwnd, err := workHandle(ctx)
	if err != nil {
		return Window{}, err
	}
	if WorkWindow(ctx) != "" {
		return describeWindowsWindow(hwnd, true)
	}
	if hwnd == 0 {
		return Window{}, fmt.Errorf("%w: no active desktop window", ErrWindowChanging)
	}
	w, err := describeWindowsWindow(hwnd, true)
	if err != nil {
		if current, _, _ := foregroundWindow.Call(); current != hwnd {
			return Window{}, fmt.Errorf("%w: %v", ErrWindowChanging, err)
		}
		return Window{}, err
	}
	if windowsProtectedSurfaceProcess(w.ProcessName) {
		return Window{}, fmt.Errorf("%w: %w: Windows is locked or a protected authentication surface is active", ErrUnavailable, ErrProtectedSurface)
	}
	if current, _, _ := foregroundWindow.Call(); current != hwnd {
		return Window{}, fmt.Errorf("%w: foreground window changed during observation", ErrWindowChanging)
	}
	return w, nil
}

func processImagePath(pid uint32) string {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(handle)
	return windowsProcessPath(handle)
}

func filepathBase(path string) string {
	if i := strings.LastIndexAny(path, `\/`); i >= 0 {
		return path[i+1:]
	}
	return path
}

type monitorInfo struct {
	size          uint32
	monitor, work winRect
	flags         uint32
	device        [32]uint16
}

type monitorList struct {
	items []Display
	err   error
}

var monitorCallback = windows.NewCallback(func(monitor, _, _ uintptr, list *monitorList) uintptr {
	var info monitorInfo
	info.size = uint32(unsafe.Sizeof(info))
	ok, _, err := getMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		list.err = winError("GetMonitorInfoW", err)
		return 0
	}
	list.items = append(list.items, Display{ID: windows.UTF16ToString(info.device[:]), Primary: info.flags&1 != 0,
		Bounds: BoundsOf(info.monitor.image())})
	return 1
})

func (winDesktop) Displays(ctx context.Context) ([]Display, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return nil, err
	}
	defer end()
	var list monitorList
	ok, _, err := enumMonitors.Call(0, 0, monitorCallback, uintptr(unsafe.Pointer(&list)))
	if list.err != nil {
		return nil, list.err
	}
	if ok == 0 {
		return nil, winError("EnumDisplayMonitors", err)
	}
	return list.items, nil
}

// INPUT has a platform-aligned union whose largest member is MOUSEINPUT.
type mouseInput struct {
	x, y              int32
	data, flags, time uint32
	extra             uintptr
}
type keyInput struct {
	vk, scan    uint16
	flags, time uint32
	extra       uintptr
}
type winInput struct {
	kind  uint32
	union mouseInput
}

func keyboardInput(scan uint16, release bool) winInput {
	evt := winInput{kind: 1}
	key := (*keyInput)(unsafe.Pointer(&evt.union))
	key.scan, key.flags = scan, 4 // KEYEVENTF_UNICODE
	if release {
		key.flags |= 2
	}
	return evt
}

func submitWindows(events []winInput) error {
	if len(events) == 0 {
		return nil
	}
	size := unsafe.Sizeof(events[0])
	count, _, err := sendInput.Call(uintptr(len(events)), uintptr(unsafe.Pointer(&events[0])), size)
	if int(count) == len(events) {
		return nil
	}
	if count < uintptr(len(events)) && count%2 != 0 {
		release := events[count]
		if release.kind == 1 && (*keyInput)(unsafe.Pointer(&release.union)).flags&keyEventKeyUp != 0 ||
			release.kind == 0 && (release.union.flags == 4 || release.union.flags == 16) {
			sendInput.Call(1, uintptr(unsafe.Pointer(&release)), size)
		}
	}
	return winError("SendInput", err)
}

func (d winDesktop) Click(ctx context.Context, p image.Point, button string, double bool) error {
	count := 1
	if double {
		count = 2
	}
	return d.ClickWithOptions(ctx, p, button, count, 0)
}

func (winDesktop) ClickWithOptions(ctx context.Context, p image.Point, button string, count int, modifiers Modifier) error {
	end, err := beginWindows(ctx)
	if err != nil {
		return err
	}
	defer end()
	if count < 1 || count > 3 {
		return errors.New("click count must be between 1 and 3")
	}
	var down, up uint32
	switch button {
	case "left":
		down, up = 2, 4
	case "right":
		down, up = 8, 16
	default:
		return errors.New("unsupported mouse button")
	}
	if WorkWindow(ctx) != "" {
		return clickWork(ctx, p, button, count, modifiers)
	}
	if err := moveWindows(ctx, p); err != nil {
		return err
	}
	var events, release []winInput
	for _, m := range windowsModifierVK {
		if modifiers&m.bit != 0 {
			events = append(events, virtualKeyInput(m.vk, false))
		}
	}
	events = append(events, winInput{union: mouseInput{flags: down}}, winInput{union: mouseInput{flags: up}})
	for i := len(windowsModifierVK) - 1; i >= 0; i-- {
		m := windowsModifierVK[i]
		if modifiers&m.bit != 0 {
			release = append(release, virtualKeyInput(m.vk, true))
		}
	}
	events = append(events, release...)
	doubleClickMS, _, _ := user32.NewProc("GetDoubleClickTime").Call()
	for i := 0; i < count; i++ {
		if i != 0 {
			if err := wait(ctx, time.Duration(doubleClickMS/4)*time.Millisecond); err != nil {
				return err
			}
		}
		if err := checkWindowsClick(ctx, p); err != nil {
			return err
		}
		showPointer(ctx, 0, p, pointerClicks)
		if err := submitWindows(events); err != nil {
			_ = submitWindows(append([]winInput{{union: mouseInput{flags: up}}}, release...))
			return err
		}
	}
	return nil
}

func (winDesktop) Type(ctx context.Context, text string, delay time.Duration) error {
	end, err := beginWindows(ctx)
	if err != nil {
		return err
	}
	defer end()
	if WorkWindow(ctx) != "" {
		return errWorkKeys
	}
	if err := checkWindowsKeyboard(ctx, false); err != nil {
		return err
	}
	if delay == 0 {
		return typeAtOnce(ctx, text)
	}
	sent := false
	for _, char := range text {
		if err := checkWindowsKeyboard(ctx, sent); err != nil {
			return err
		}
		var buf [4]winInput
		var units [2]uint16
		events := buf[:0]
		for _, unit := range utf16.AppendRune(units[:0], char) {
			events = append(events, keyboardInput(unit, false), keyboardInput(unit, true))
		}
		if err := submitWindows(events); err != nil {
			return err
		}
		sent = true
		if err := wait(ctx, delay); err != nil {
			return err
		}
	}
	return nil
}
