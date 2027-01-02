package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"path/filepath"
	"slices"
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

func windowsProtectedSurfaceProcess(name string) bool {
	return windowsProtectedName(filepath.Base(strings.TrimSpace(name)))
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
		w.Elevated = moreRights(err, pid)
		w.ProcessName = windowsProcessName(pid)
		w.Refusal = windowRefusal(w.ProcessName, pid == windows.GetCurrentProcessId(), w.ProcessName != "", w.Elevated, agentElevated(), false)
		return w, nil
	}
	defer windows.CloseHandle(process)
	path := windowsProcessPath(process)
	if path == "" {
		w.Refusal = RefusedUnidentified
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
		// A window is controllable when the OS verifies the same user,
		// interactive session and sufficient integrity. The elevated flag
		// remains truthful for downstream capture and input checks.
		w.Controllable = err == nil && size == 4 && windowsOwnerAuthorizedTarget(pid, token)
	} else {
		// Windows keeps the token of a program with more rights from this one.
		w.Elevated = moreRights(err, pid)
	}
	// Never allow the control plane, sign-in and consent surfaces or password
	// managers to become an application scope.
	w.Refusal = windowRefusal(w.ProcessName, pid == windows.GetCurrentProcessId(), true, w.Elevated, agentElevated(), w.Controllable)
	w.Controllable = w.Refusal == ""
	w.ShellSurface = windowsShellSurface(windowsClassName(hwnd), w, windowsExplorerScopeID())
	return w, nil
}

// moreRights tells whether err means a program that Windows keeps from this
// one, like an elevated tool for remote support. A sign-in or consent window is
// none: it must never be passed by.
func moreRights(err error, pid uint32) bool {
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return false
	}
	name := windowsProcessName(pid)
	return name != "" && !windowsProtectedSurfaceProcess(name)
}

// windowsProcessName works for programs that may not be opened, too.
func windowsProcessName(pid uint32) string {
	list, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(list)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(list, &entry); err == nil; err = windows.Process32Next(list, &entry) {
		if entry.ProcessID == pid {
			return windows.UTF16ToString(entry.ExeFile[:])
		}
	}
	return ""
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
	if WorkWindow(ctx) != "" {
		target, err := workWindowAt(ctx, p)
		return target.window, err
	}
	point := uint64(uint32(p.X)) | uint64(uint32(p.Y))<<32
	hwnd, _, _ := windowFromPoint.Call(uintptr(point))
	if hwnd == 0 {
		return Window{}, ErrScopeDenied
	}
	// Resolve a child as well as the top-level HWND. Cross-process children
	// cannot inherit approval from a parent application. A Store app is always
	// one inside the frame of Windows; there the evidence decides.
	child, err := describeWindowsWindow(hwnd, false)
	if err != nil {
		return Window{}, ErrUncontrollableWindow
	}
	if !child.Controllable {
		return Window{}, Refused(child)
	}
	root, _, _ := getAncestor.Call(hwnd, 2) // GA_ROOT
	if root == hwnd {
		return child, nil
	}
	top, err := describeWindowsWindow(root, false)
	if err != nil || top.ScopeID != child.ScopeID && !storeContent(root, hwnd) {
		return Window{}, ErrScopeDenied
	}
	return top, nil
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
	item := windowsScopeLayer{hwnd: hwnd, window: w}
	// Never trust a class name, style or process alone. The private
	// registration lives from before ShowWindow until before DestroyWindow.
	if w.PID == int(windows.GetCurrentProcessId()) {
		raw, registered := goldenStates.Load(hwnd)
		class := windowsClassName(hwnd)
		if registered || class == goldenClass {
			if !registered {
				list.err = fmt.Errorf("%w: indicator registration changed during capture", ErrWindowChanging)
				return 0
			}
			state := raw.(*goldenWindowState)
			if !state.registration.matches(hwnd, w, class) {
				list.err = fmt.Errorf("%w: inconsistent local indicator identity", ErrCaptureInvalid)
				return 0
			}
			if state.pointer {
				return 1 // it takes no input and moves, so it is no part of the stack
			}
			item.indicator = &state.registration
		}
	}
	list.items = append(list.items, item)
	return 1
})

func windowsStack() ([]windowsScopeLayer, error) {
	var list windowsScopeLayers
	if ok, _, err := enumWindows.Call(scopeLayerCallback, uintptr(unsafe.Pointer(&list))); ok == 0 && list.err == nil {
		return nil, winError("EnumWindows", err)
	}
	return list.items, list.err
}

// windowsStackOf leaves only the work window and what it owns, if the call has
// one. What lies in front of it neither hides it nor gets into the picture.
func windowsStackOf(ctx context.Context) ([]windowsScopeLayer, error) {
	stack, err := windowsStack()
	if err != nil || WorkWindow(ctx) == "" {
		return stack, err
	}
	root, err := windowsHandleOf(WorkWindow(ctx))
	if err != nil {
		return nil, err
	}
	own := stack[:0]
	for _, item := range stack {
		owner, _, _ := getAncestor.Call(item.hwnd, 3) // GA_ROOTOWNER
		if item.hwnd == root || owner == root && item.indicator == nil {
			own = append(own, item)
		}
	}
	return own, nil
}

type windowsScopeFrame struct {
	image  image.Image
	report CaptureReport
	err    error
}

func (winDesktop) CaptureScoped(ctx context.Context, region image.Rectangle, allow func(Window) bool) (image.Image, error) {
	// PrintWindow is synchronous and the rendering application can hang.
	// Keep at most one render in flight and bound the caller's wait.
	parent := ctx
	ctx, cancel := context.WithTimeout(parent, scopedCaptureBound)
	defer cancel()
	// A late render may outlive this call. It fills its own copy.
	var report CaptureReport
	if requestedCaptureReport(parent) != nil {
		ctx = WithCaptureReport(ctx, &report)
	}
	select {
	case captureScopeSlot <- struct{}{}:
	case <-ctx.Done():
		return nil, scopedCaptureTimeout(parent, ctx)
	}
	result := make(chan windowsScopeFrame, 1)
	go func() {
		defer func() { <-captureScopeSlot }()
		img, err := captureScopedWindows(ctx, region, allow)
		result <- windowsScopeFrame{img, report, err}
	}()
	select {
	case frame := <-result:
		if frame.err != nil && errors.Is(frame.err, context.DeadlineExceeded) {
			if err := scopedCaptureTimeout(parent, ctx); err != nil {
				return nil, err
			}
		}
		ReportCapture(parent, frame.report)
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
	before, err := windowsStackOf(ctx)
	if err != nil {
		return nil, err
	}
	layers := make([]scopeLayer, 0, len(before))
	var rendered []Window

	totalPixels := int64(region.Dx()) * int64(region.Dy())
	for _, item := range visibleWindowsLayers(before, region) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		w := item.window
		rect := image.Rect(w.X, w.Y, w.X+w.Width, w.Y+w.Height)
		layer := scopeLayer{rect: rect}
		pixels := int64(rect.Dx()) * int64(rect.Dy())
		if w.ShellSurface && w.Controllable && allow(w) {
			layer.rect = rect.Intersect(region)
			layer.pixels = shellSurfacePixels(ctx, layer.rect)
			rendered = append(rendered, w)
		} else if w.Controllable && allow(w) && pixels <= int64(MaxCapturePixels)-totalPixels {
			totalPixels += pixels
			layer.pixels, layer.masked, err = captureScopedWindowsLayer(ctx, item, rect, allow)
			if err != nil && ShellWindow(w) && ctx.Err() == nil && !errors.Is(err, ErrWindowChanging) {
				// A piece of the shell that cannot be drawn alone, like the
				// Start button of some themes. Left out, it hides nothing and
				// shows nothing: what lies below has its own permission.
				err = nil
				continue
			}
			rendered = append(rendered, w)
			if err != nil {
				return nil, err
			}
		}
		layers = append(layers, layer)
	}
	if err := reassertWindowsCaptureDPI(); err != nil {
		return nil, err
	}
	after, err := windowsStackOf(ctx)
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
	recordCapture(ctx, region, layers)
	return compositeScoped(region, layers), ctx.Err()
}

// shellSurfacePixels reads the desktop or the taskbar from the screen. Windows
// draws them itself: asked for one of them alone, current versions fail. Every
// window in front has its own layer above, its pixels or black, so none of
// them shows through. What cannot be read stays black.
func shellSurfacePixels(ctx context.Context, rect image.Rectangle) image.Image {
	if rect.Empty() {
		return nil
	}
	img, err := captureWindows(WithToolObservation(ctx), &rect, true)
	if err != nil {
		return nil
	}
	return img
}

// captureScopedWindowsLayer also returns the child surfaces it masked.
func captureScopedWindowsLayer(ctx context.Context, item windowsScopeLayer, rect image.Rectangle, allow func(Window) bool) (image.Image, []image.Rectangle, error) {
	if wgcEnabled() {
		if img, masks, err := renderScopedWindowWGC(ctx, item, rect, allow); err == nil {
			return img, masks, nil
		} else if !errors.Is(err, ErrUnavailable) {
			return nil, nil, err
		}
	}
	return renderScopedPrintWindow(item, rect, printWindowRenderFullContent, allow)
}

func printScopedWindow(item windowsScopeLayer, rect image.Rectangle) (image.Image, error) {
	return printScopedWindowFlags(item, rect, printWindowRenderFullContent)
}

func printScopedWindowFlags(item windowsScopeLayer, rect image.Rectangle, flags uintptr) (image.Image, error) {
	return printScopedWindowWithGrant(item, rect, flags, nil)
}

// Native rendering calls may leave the calling thread in a different DPI
// context (observed after PrintWindow at 125%). Reassert physical geometry
// only on the OS thread locked by beginWindows; its cleanup restores the
// original context. Never compare a virtualized rect with physical pixels.
func reassertWindowsCaptureDPI() error {
	if previous, _, err := setThreadDPI.Call(^uintptr(3)); previous == 0 {
		return fmt.Errorf("%w: cannot restore per-monitor physical DPI: %v", ErrUnavailable, err)
	}
	return nil
}

func printScopedWindowWithGrant(item windowsScopeLayer, rect image.Rectangle, flags uintptr, allow func(Window) bool) (image.Image, error) {
	img, _, err := renderScopedPrintWindow(item, rect, flags, allow)
	return img, err
}

func renderScopedPrintWindow(item windowsScopeLayer, rect image.Rectangle, flags uintptr, allow func(Window) bool) (image.Image, []image.Rectangle, error) {
	if err := reassertWindowsCaptureDPI(); err != nil {
		return nil, nil, err
	}
	dc, _, err := createMemDC.Call(0)
	if dc == 0 {
		return nil, nil, winError("CreateCompatibleDC", err)
	}
	defer deleteDC.Call(dc)
	info := bitmapHeader{width: int32(rect.Dx()), height: -int32(rect.Dy()), planes: 1, bits: 32}
	info.size = uint32(unsafe.Sizeof(info))
	var pixels *byte
	bitmap, _, err := createDIB.Call(dc, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&pixels)), 0, 0)
	if bitmap == 0 || pixels == nil {
		return nil, nil, winError("CreateDIBSection", err)
	}
	defer deleteGDIObject.Call(bitmap)
	previous, _, err := selectObject.Call(dc, bitmap)
	if previous == 0 || previous == ^uintptr(0) {
		return nil, nil, winError("SelectObject", err)
	}
	defer selectObject.Call(dc, previous)
	src := unsafe.Slice(pixels, rect.Dx()*rect.Dy()*4)
	initializePrintWindowDIB(src)
	children, err := scopedWindowsChildSnapshot(item, allow)
	if err != nil {
		return nil, nil, err
	}
	// Render only this HWND into a private DIB. Never read desktop pixels.
	ok, _, err := printWindow.Call(item.hwnd, dc, flags)
	if ok == 0 {
		return nil, nil, fmt.Errorf("%w: %w", ErrCaptureInvalid, winError("PrintWindow", err))
	}
	if ok, _, err := flushGDI.Call(); ok == 0 {
		return nil, nil, fmt.Errorf("%w: %w", ErrCaptureInvalid, winError("GdiFlush", err))
	}
	if err := reassertWindowsCaptureDPI(); err != nil {
		return nil, nil, err
	}
	current, err := describeWindowsWindow(item.hwnd, false)
	if err != nil || current != item.window {
		return nil, nil, fmt.Errorf("%w: window identity changed during scoped capture", ErrWindowChanging)
	}
	after, err := scopedWindowsChildSnapshot(item, allow)
	if err != nil {
		return nil, nil, err
	}
	if err := confirmWindowsChildSnapshot(children, after); err != nil {
		return nil, nil, err
	}
	masks := append(append([]image.Rectangle(nil), children.masked...), after.masked...)
	required := make([]image.Rectangle, 0, len(children.approved))
	for _, renderer := range children.approved {
		required = append(required, renderer.entry.rect)
	}
	out, err := decodePrintWindowDIB(src, rect, required, masks)
	if err != nil {
		return nil, nil, err
	}
	maskForeignWindows(out, rect, masks)
	return out, masks, nil
}

var (
	getCursorPosition = user32.NewProc("GetCursorPos")
	getGUIThreadInfo  = user32.NewProc("GetGUIThreadInfo")
	enumChildWindows  = user32.NewProc("EnumChildWindows")
)

// Collect only bounded geometry and identities inside the Win32 callback.
// A fixed array avoids retaining an allocating slice across a native callback.
type foreignChildEntry struct {
	hwnd uintptr
	pid  uint32
	tid  uintptr
	rect image.Rectangle
}

type foreignChildList struct {
	pid     int
	count   int
	entries [128]foreignChildEntry
	unknown bool
}

var foreignChildCallback = windows.NewCallback(func(hwnd uintptr, list *foreignChildList) uintptr {
	if visible, _, _ := isWindowVisible.Call(hwnd); visible == 0 {
		return 1
	}
	var pid uint32
	tid, _, _ := windowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if tid == 0 || pid == 0 {
		list.unknown = true
		return 0
	}
	if int(pid) == list.pid {
		return 1
	}
	var bounds winRect
	if ok, _, _ := windowRect.Call(hwnd, uintptr(unsafe.Pointer(&bounds))); ok == 0 || list.count >= len(list.entries) {
		list.unknown = true
		return 0
	}
	list.entries[list.count] = foreignChildEntry{hwnd: hwnd, pid: pid, tid: tid, rect: bounds.image()}
	list.count++
	return 1
})

type approvedRendererChild struct {
	entry   foreignChildEntry
	window  Window
	started int64
}

type windowsChildSnapshot struct {
	masked   []image.Rectangle
	approved []approvedRendererChild
}

type windowsProcessFacts struct {
	sid     string
	session uint32
	spawner int
	started int64
}

// windowsProcess reads every fact through one handle, so they all describe the
// same process even if the PID is reused right after.
func windowsProcess(pid uint32) (windowsProcessFacts, bool) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return windowsProcessFacts{}, false
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return windowsProcessFacts{}, false
	}
	defer token.Close()
	u, err := token.GetTokenUser()
	if err != nil || u == nil || u.User.Sid == nil {
		return windowsProcessFacts{}, false
	}
	facts := windowsProcessFacts{sid: u.User.Sid.String()}
	if ok, _, _ := kernel.NewProc("ProcessIdToSessionId").Call(uintptr(pid), uintptr(unsafe.Pointer(&facts.session))); ok == 0 || facts.session == 0 {
		return windowsProcessFacts{}, false
	}
	var basic windows.PROCESS_BASIC_INFORMATION
	if err := windows.NtQueryInformationProcess(process, windows.ProcessBasicInformation, unsafe.Pointer(&basic), uint32(unsafe.Sizeof(basic)), nil); err != nil ||
		basic.UniqueProcessId != uintptr(pid) {
		return windowsProcessFacts{}, false
	}
	facts.spawner = int(basic.InheritedFromUniqueProcessId)
	var created, exited, kernelTime, userTime windows.Filetime
	if err := windows.GetProcessTimes(process, &created, &exited, &kernelTime, &userTime); err != nil {
		return windowsProcessFacts{}, false
	}
	facts.started = int64(created.HighDateTime)<<32 | int64(created.LowDateTime)
	return facts, true
}

// windowsCapturable is false when the application asked Windows to keep the
// window out of captures, and also when that setting cannot be read.
func windowsCapturable(hwnd uintptr) bool {
	var affinity uint32
	ok, _, _ := goldenGetDisplayAffinity.Call(hwnd, uintptr(unsafe.Pointer(&affinity)))
	return ok != 0 && affinity == 0
}

// windowsRendererOrigin collects the evidence for one candidate child of the
// captured top-level window. Any failed query leaves a denying zero value.
func windowsRendererOrigin(item windowsScopeLayer, entry foreignChildEntry) rendererOrigin {
	owner, ownerOK := windowsProcess(uint32(item.window.PID))
	renderer, rendererOK := windowsProcess(entry.pid)
	if !ownerOK || !rendererOK {
		return rendererOrigin{}
	}
	parent, _, _ := getAncestor.Call(entry.hwnd, 1) // GA_PARENT
	root, _, _ := getAncestor.Call(entry.hwnd, 2)   // GA_ROOT
	return rendererOrigin{
		ownerStarted: owner.started, started: renderer.started, spawnerPID: renderer.spawner,
		sameUser:   owner.sid == renderer.sid && owner.session == renderer.session,
		attached:   parent == item.hwnd && root == item.hwnd,
		capturable: windowsCapturable(item.hwnd),
	}
}

func scopedWindowsChildSnapshot(item windowsScopeLayer, allow func(Window) bool) (windowsChildSnapshot, error) {
	if err := reassertWindowsCaptureDPI(); err != nil {
		return windowsChildSnapshot{}, err
	}
	list := new(foreignChildList)
	list.pid = item.window.PID
	enumChildWindows.Call(item.hwnd, foreignChildCallback, uintptr(unsafe.Pointer(list)))
	if err := reassertWindowsCaptureDPI(); err != nil {
		return windowsChildSnapshot{}, err
	}
	if list.unknown {
		return windowsChildSnapshot{}, ErrUncontrollableWindow
	}
	result := windowsChildSnapshot{}
	for _, entry := range list.entries[:list.count] {
		approved := false
		// Do not inspect other applications' pixels or treat ownership alone
		// as approval. The narrow renderer case is independently authorized.
		if class := windowsClassName(entry.hwnd); allow != nil && slices.Contains(rendererClasses, class) {
			child, err := describeWindowsWindow(entry.hwnd, false)
			if err == nil && child.PID == int(entry.pid) && child.WindowID == windowHandleID(entry.hwnd, entry.pid, entry.tid) &&
				child.Bounds == BoundsOf(entry.rect) && child.ScopeID == item.window.ScopeID {
				origin := windowsRendererOrigin(item, entry)
				if independentlyApprovedRenderer(item.window, child, class, origin, allow) {
					result.approved = append(result.approved, approvedRendererChild{entry: entry, window: child, started: origin.started})
					approved = true
				}
			}
		}
		if !approved && allow != nil && storeContent(item.hwnd, entry.hwnd) && windowsCapturable(item.hwnd) {
			child, err := describeWindowsWindow(entry.hwnd, false)
			process, ok := windowsProcess(entry.pid)
			if err == nil && ok && child.PID == int(entry.pid) && child.WindowID == windowHandleID(entry.hwnd, entry.pid, entry.tid) &&
				child.Controllable && allow(item.window) && allow(child) {
				result.approved = append(result.approved, approvedRendererChild{entry: entry, window: child, started: process.started})
				approved = true
			}
		}
		if !approved {
			result.masked = append(result.masked, entry.rect)
		}
	}
	if err := reassertWindowsCaptureDPI(); err != nil {
		return windowsChildSnapshot{}, err
	}
	return result, nil
}

func confirmWindowsChildSnapshot(before, after windowsChildSnapshot) error {
	if !slices.Equal(before.approved, after.approved) {
		return fmt.Errorf("%w: independently approved renderer changed during capture", ErrWindowChanging)
	}
	return nil
}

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
		if err != nil || !focus.Controllable || focus.ScopeID != active.ScopeID && !storeContent(info.active, info.focus) {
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
