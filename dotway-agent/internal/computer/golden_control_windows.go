//go:build windows

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	goldenRegisterClassEx      = user32.NewProc("RegisterClassExW")
	goldenCreateWindowEx       = user32.NewProc("CreateWindowExW")
	goldenDestroyWindow        = user32.NewProc("DestroyWindow")
	goldenDefWindowProc        = user32.NewProc("DefWindowProcW")
	layeredUpdate              = user32.NewProc("UpdateLayeredWindow")
	badgeDC                    = goldenGDI32.NewProc("CreateCompatibleDC")
	badgeFreeDC                = goldenGDI32.NewProc("DeleteDC")
	badgeDIB                   = goldenGDI32.NewProc("CreateDIBSection")
	badgeSetCursor             = user32.NewProc("SetCursor")
	badgeCapture               = user32.NewProc("SetCapture")
	badgeRelease               = user32.NewProc("ReleaseCapture")
	goldenVisible              = user32.NewProc("IsWindowVisible")
	goldenUpdate               = user32.NewProc("UpdateWindow")
	goldenSetWindowPos         = user32.NewProc("SetWindowPos")
	goldenSetDisplayAffinity   = user32.NewProc("SetWindowDisplayAffinity")
	goldenGetDisplayAffinity   = user32.NewProc("GetWindowDisplayAffinity")
	goldenGetMessage           = user32.NewProc("GetMessageW")
	goldenTranslateMessage     = user32.NewProc("TranslateMessage")
	goldenDispatchMessage      = user32.NewProc("DispatchMessageW")
	goldenPostThreadMessage    = user32.NewProc("PostThreadMessageW")
	goldenPostMessage          = user32.NewProc("PostMessageW")
	goldenIsWindow             = user32.NewProc("IsWindow")
	goldenKernel32             = windows.NewLazySystemDLL("kernel32.dll")
	goldenGetCurrentThreadID   = goldenKernel32.NewProc("GetCurrentThreadId")
	goldenGetModuleHandle      = goldenKernel32.NewProc("GetModuleHandleW")
	goldenBeginPaint           = user32.NewProc("BeginPaint")
	goldenEndPaint             = user32.NewProc("EndPaint")
	goldenMonitorFromWindow    = user32.NewProc("MonitorFromWindow")
	goldenGetWindowRect        = user32.NewProc("GetWindowRect")
	goldenInvalidateRect       = user32.NewProc("InvalidateRect")
	goldenSetTimer             = user32.NewProc("SetTimer")
	goldenKillTimer            = user32.NewProc("KillTimer")
	goldenRegisterHotKey       = user32.NewProc("RegisterHotKey")
	goldenUnregisterHotKey     = user32.NewProc("UnregisterHotKey")
	goldenSystemParametersInfo = user32.NewProc("SystemParametersInfoW")
	goldenGetDPIForWindow      = user32.NewProc("GetDpiForWindow")
	goldenGetAwareness         = user32.NewProc("GetWindowDpiAwarenessContext")
	goldenEqualAwareness       = user32.NewProc("AreDpiAwarenessContextsEqual")
	goldenLoadCursor           = user32.NewProc("LoadCursorW")
	goldenTrackMouseEvent      = user32.NewProc("TrackMouseEvent")

	goldenGDI32            = windows.NewLazySystemDLL("gdi32.dll")
	goldenCreateSolidBrush = goldenGDI32.NewProc("CreateSolidBrush")
	goldenDeleteObject     = goldenGDI32.NewProc("DeleteObject")

	goldenUser32FillRect = user32.NewProc("FillRect")

	goldenDWM                   = windows.NewLazySystemDLL("dwmapi.dll")
	goldenDWMFlush              = goldenDWM.NewProc("DwmFlush")
	goldenDWMSetWindowAttribute = goldenDWM.NewProc("DwmSetWindowAttribute")
)

const (
	goldenWS_POPUP          = 0x80000000
	goldenWS_EX_TOPMOST     = 0x00000008
	goldenWS_EX_TRANSPARENT = 0x00000020
	goldenWS_EX_TOOLWINDOW  = 0x00000080
	goldenWS_EX_LAYERED     = 0x00080000
	goldenWS_EX_NOACTIVATE  = 0x08000000
	goldenSWP_NOACTIVATE    = 0x0010
	goldenSWP_SHOWWINDOW    = 0x0040
	goldenHWND_TOPMOST      = ^uintptr(0)

	goldenWM_PAINT         = 0x000F
	goldenWM_ERASEBKGND    = 0x0014
	goldenWM_MOUSEACTIVATE = 0x0021
	goldenWM_NCHITTEST     = 0x0084
	goldenWM_TIMER         = 0x0113
	goldenWM_LBUTTONUP     = 0x0202
	goldenWM_HOTKEY        = 0x0312
	goldenWM_QUIT          = 0x0012

	goldenHTCLIENT      = 1
	goldenMA_NOACTIVATE = 3

	goldenWM_LBUTTONDOWN             = 0x0201
	goldenWM_MOUSEMOVE               = 0x0200
	goldenWM_MOUSELEAVE              = 0x02A3
	goldenSPI_GETCLIENTAREAANIMATION = 0x1042
	goldenTME_LEAVE                  = 0x00000002

	goldenDWMWA_SYSTEMBACKDROP_TYPE = 38
	goldenDWMSBT_TRANSIENTWINDOW    = 3

	goldenHotkeyID     = 0xD079
	goldenMOD_ALT      = 0x0001
	goldenMOD_CONTROL  = 0x0002
	goldenMOD_SHIFT    = 0x0004
	goldenMOD_NOREPEAT = 0x4000
	goldenVK_F12       = 0x7B
)

type goldenRect struct {
	Left, Top, Right, Bottom int32
}

type goldenPoint struct{ X, Y int32 }

type goldenPaintStruct struct {
	HDC         uintptr
	Erase       int32
	Paint       goldenRect
	Restore     int32
	IncUpdate   int32
	RGBReserved [32]byte
}

type goldenMessage struct {
	HWND    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Point   goldenPoint
	Private uint32
}

type goldenTrackMouse struct {
	Size      uint32
	Flags     uint32
	HWND      uintptr
	HoverTime uint32
}

type goldenWindowClass struct {
	Size        uint32
	Style       uint32
	WndProc     uintptr
	ClassExtra  int32
	WindowExtra int32
	Instance    uintptr
	Icon        uintptr
	Cursor      uintptr
	Background  uintptr
	MenuName    *uint16
	ClassName   *uint16
	SmallIcon   uintptr
}

type goldenBitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type goldenBitmapInfo struct {
	Header goldenBitmapInfoHeader
	Colors [1]uint32
}

type goldenWindowState struct {
	registration  goldenRegistration
	lease         *windowsGoldenLease
	layout        goldenLayout
	brush         *badgePainter
	dpi           int
	dragging      bool
	anchor        image.Point
	stopVisual    stopVisual
	trackingMouse bool
	promptChoice  int
	promptHover   int
	glass         uintptr

	pointer bool // of an agent; see agent_pointer_windows.go
}
type goldenPresentation struct {
	mode           ControlMode
	title          *string
	collapsePrompt bool
	ack            chan error
}

type windowsGoldenLease struct {
	vietnamese *atomic.Bool
	target     Window
	work       string // the window worked in behind the one in front, or ""
	displays   []Display
	updates    chan goldenPresentation
	mode       computerModeAlias
	taskTitle  string
	prompt     *PromptDecision
	stop       chan struct{}
	done       chan struct{}

	stopOnce  sync.Once
	closeOnce sync.Once
	stopped   atomic.Bool
	lost      atomic.Bool // ended without Stop and without Close
	closed    atomic.Bool
	threadID  atomic.Uint32

	mu               sync.Mutex
	windows          []uintptr
	waiting          time.Time
	hotkeyRegistered bool
	reducedMotion    bool
	started          time.Time
}

// computerModeAlias keeps the atomic/local overlay implementation independent
// from any remote string or task content.
type computerModeAlias = ControlMode

var (
	goldenClassOnce sync.Once
	goldenClassErr  error
	goldenClassName = windows.StringToUTF16Ptr(goldenClass)
	goldenStates    sync.Map // HWND -> *goldenWindowState

)

func goldenTrackLeave(hwnd uintptr, state *goldenWindowState) {
	if state.trackingMouse {
		return
	}
	track := goldenTrackMouse{Size: uint32(unsafe.Sizeof(goldenTrackMouse{})), Flags: goldenTME_LEAVE, HWND: hwnd}
	if ok, _, _ := goldenTrackMouseEvent.Call(uintptr(unsafe.Pointer(&track))); ok != 0 {
		state.trackingMouse = true
	}
}

func goldenSetStopVisual(hwnd uintptr, state *goldenWindowState, visual stopVisual) {
	if state.stopVisual == visual {
		return
	}
	state.stopVisual = visual
	if state.lease != nil {
		if err := state.lease.drawBadge(hwnd, state); err != nil {
			state.lease.stopNow()
		}
	}
}

var goldenWndProc = windows.NewCallback(func(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	raw, ok := goldenStates.Load(hwnd)
	if ok && raw.(*goldenWindowState).lease == nil {
		// Passive material is owned and destroyed exclusively by its badge.
		switch msg {
		case 0x10: // WM_CLOSE
			return 0
		case goldenWM_NCHITTEST:
			return ^uintptr(0) // HTTRANSPARENT
		case goldenWM_MOUSEACTIVATE:
			return goldenMA_NOACTIVATE
		}
		ok = false
	}
	if !ok {
		result, _, _ := goldenDefWindowProc.Call(hwnd, uintptr(msg), wParam, lParam)
		return result
	}
	state := raw.(*goldenWindowState)
	switch msg {
	case 0x0020: // WM_SETCURSOR
		if state.stopVisual != stopNormal && !state.dragging {
			if hand, _, _ := goldenLoadCursor.Call(0, 32649); hand != 0 {
				badgeSetCursor.Call(hand)
				return 1
			}
		}
	case 0x001a, 0x031e: // WM_SETTINGCHANGE, WM_DWMCOMPOSITIONCHANGED
		if state.glass != 0 {
			state.dropGlass()
			if err := state.lease.drawBadge(hwnd, state); err != nil {
				state.lease.stopNow()
			}
		}
	case goldenWM_ERASEBKGND:
		return 1
	case goldenWM_MOUSEACTIVATE:
		return goldenMA_NOACTIVATE
	case goldenWM_NCHITTEST:
		// Per-pixel transparent areas of a layered HWND pass through natively.
		return goldenHTCLIENT
	case goldenWM_LBUTTONDOWN:
		pt := image.Pt(int(int16(lParam)), int(int16(lParam>>16)))
		if pt.In(state.layout.stop) {
			state.lease.stopNow()
			goldenSetStopVisual(hwnd, state, stopPressed)
		} else if state.lease.prompt != nil && pt.Y >= goldenScale(84, state.dpi) {
			state.promptChoice = -2
			if (state.lease.reducedMotion || time.Since(state.lease.started) >= promptExpandTime) && nativePromptHardwareInput() {
				state.promptChoice = goldenPromptChoice(pt, state.layout, state.dpi, len(state.lease.prompt.prompt.Options))
			}
		} else if (state.lease.prompt != nil && pt.Y < goldenScale(80, state.dpi)) || state.layout.contains(pt) {
			state.dragging = true
			state.anchor = pt
			badgeCapture.Call(hwnd)
		}
		return 0
	case goldenWM_MOUSEMOVE:
		pt := image.Pt(int(int16(lParam)), int(int16(lParam>>16)))
		goldenTrackLeave(hwnd, state)
		if state.lease.prompt != nil && (state.lease.reducedMotion || time.Since(state.lease.started) >= promptExpandTime) {
			h := goldenPromptChoice(pt, state.layout, state.dpi, len(state.lease.prompt.prompt.Options))
			if h != state.promptHover {
				state.promptHover = h
				_ = state.lease.drawBadge(hwnd, state)
			}
		}
		if !state.dragging && !state.lease.stopped.Load() {
			if pt.In(state.layout.stop) {
				goldenSetStopVisual(hwnd, state, stopHover)
			} else {
				goldenSetStopVisual(hwnd, state, stopNormal)
			}
		}
		if state.dragging && wParam&1 != 0 {
			p := state.layout.clamp(goldenBounds(hwnd).Min.Add(pt.Sub(state.anchor)))
			goldenSetWindowPos.Call(hwnd, goldenHWND_TOPMOST, uintptr(p.X), uintptr(p.Y), 0, 0, 1|goldenSWP_NOACTIVATE)
			state.moveGlass(hwnd)
		}
		return 0
	case goldenWM_MOUSELEAVE:
		state.trackingMouse = false
		if state.lease.prompt != nil && state.promptHover != -2 {
			state.promptHover = -2
			_ = state.lease.drawBadge(hwnd, state)
		}
		if !state.dragging && !state.lease.stopped.Load() {
			goldenSetStopVisual(hwnd, state, stopNormal)
		}
		return 0
	case goldenWM_LBUTTONUP, 0x0215, 0x001f:
		if state.lease.prompt != nil {
			pt := image.Pt(int(int16(lParam)), int(int16(lParam>>16)))
			if msg == goldenWM_LBUTTONUP && state.promptChoice != -2 && nativePromptHardwareInput() &&
				state.promptChoice == goldenPromptChoice(pt, state.layout, state.dpi, len(state.lease.prompt.prompt.Options)) {
				if state.promptChoice == -1 {
					state.lease.prompt.DeclineLocal()
				} else {
					state.lease.prompt.SelectLocal(state.promptChoice)
				}
			}
			state.promptChoice = -2
		}
		if state.dragging {
			state.dragging = false
			badgeRelease.Call()
		}
		return 0
	case goldenWM_HOTKEY:
		if wParam == goldenHotkeyID {
			state.lease.stopNow()
		}
		return 0
	case goldenWM_TIMER:
		l := state.lease
		if (l.prompt != nil && !l.reducedMotion && time.Since(l.started) < promptIconAnimTime+40*time.Millisecond) || badgeAnimating(l.started, l.waiting, l.reducedMotion) || l.stopped.Load() || state.brush.english() != state.brush.lastEnglish {
			if err := l.drawBadge(hwnd, state); err != nil {
				l.stopNow()
			}
		}
		return 0
	case goldenWM_PAINT:
		var paint goldenPaintStruct
		goldenBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&paint)))
		goldenEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&paint)))
		return 0
	case 0x10: // WM_CLOSE cannot silently suppress the indicator.
		state.lease.stopNow()
		return 0
	}
	result, _, _ := goldenDefWindowProc.Call(hwnd, uintptr(msg), wParam, lParam)
	return result
})

func (l *windowsGoldenLease) Stopped() <-chan struct{} { return l.stop }

func (l *windowsGoldenLease) stopNow() {
	l.stopOnce.Do(func() {
		l.stopped.Store(true)
		close(l.stop)
	})
}

func (l *windowsGoldenLease) Close() error {
	l.closeOnce.Do(func() {
		l.closed.Store(true)
		if tid := l.threadID.Load(); tid != 0 {
			goldenPostThreadMessage.Call(uintptr(tid), goldenWM_QUIT, 0, 0)
		}
	})
	select {
	case <-l.done:
		return nil
	case <-time.After(2 * time.Second):
		return errors.New("Golden Control overlay did not close within two seconds")
	}
}

// UpdateLayeredWindow consumes premultiplied BGRA. No capture-exclusion
// flags are set. Scoped Agent captures use the exact registration instead.
func (l *windowsGoldenLease) drawBadge(hwnd uintptr, s *goldenWindowState) error {
	age := time.Since(l.started)
	if s.glass != 0 && l.mode == ControlStandby && !l.reducedMotion && badgeElapsed(l.waiting) >= IndicatorStandby-quietFade {
		s.dropGlass()
	}
	im := s.brush.paintTask(l.mode, age, badgeElapsed(l.waiting), l.taskTitle, l.stopped.Load(), l.reducedMotion, s.stopVisual)
	if l.prompt != nil {
		im = s.brush.paintPrompt(im, l.prompt.prompt, s.layout, age, l.reducedMotion, s.promptHover)
	}
	if s.glass != 0 {
		s.tintGlassEnds(im)
	}
	if e := updateLayered(hwnd, im, nil); e != nil {
		return fmt.Errorf("render Dotway badge: %w", e)
	}
	return nil
}

func ensureGoldenClass() error {
	goldenClassOnce.Do(func() {
		instance, _, _ := goldenGetModuleHandle.Call(0)
		cursor, _, _ := goldenLoadCursor.Call(0, 32512) // IDC_ARROW
		class := goldenWindowClass{
			Size: uint32(unsafe.Sizeof(goldenWindowClass{})), WndProc: goldenWndProc,
			Instance: instance, Cursor: cursor, ClassName: goldenClassName,
		}
		if atom, _, callErr := goldenRegisterClassEx.Call(uintptr(unsafe.Pointer(&class))); atom == 0 {
			if errno, ok := callErr.(windows.Errno); !ok || errno != windows.ERROR_CLASS_ALREADY_EXISTS {
				goldenClassErr = fmt.Errorf("register Golden Control window class: %w", callErr)
			}
		}
	})
	return goldenClassErr
}

// Metadata only: never read window titles or pixels during standby.
func goldenForeground(ctx context.Context) (Window, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return Window{}, err
	}
	defer end()
	hwnd, _, _ := foregroundWindow.Call()
	if hwnd == 0 {
		return Window{}, ErrWindowChanging
	}
	return describeWindowsWindow(hwnd, false)
}

// goldenTarget is the window the badge stands for: the work window, on whatever
// display it is, or the one in front.
func goldenTarget(ctx context.Context, work string) (Window, error) {
	if work == "" {
		return goldenForeground(ctx)
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return Window{}, err
	}
	defer end()
	hwnd, err := windowsHandleOf(work)
	if err != nil {
		return Window{}, err
	}
	return describeWindowsWindow(hwnd, false)
}

func selectedGoldenDisplays(ctx context.Context, desktop winDesktop, window Window) ([]Display, error) {
	displays, err := desktop.Displays(ctx)
	if err != nil || len(displays) == 0 {
		return nil, fmt.Errorf("%w: no active display for Golden Control", ErrUnavailable)
	}
	windowRect := image.Rect(window.X, window.Y, window.X+window.Width, window.Y+window.Height)
	selected := make([]Display, 0, 2)
	for _, display := range displays {
		displayRect := image.Rect(display.X, display.Y, display.X+display.Width, display.Y+display.Height)
		if !windowRect.Intersect(displayRect).Empty() {
			selected = append(selected, display)
		}
	}
	if len(selected) == 0 {
		for _, display := range displays {
			if display.Primary {
				selected = append(selected, display)
				break
			}
		}
	}
	if len(selected) == 0 {
		selected = append(selected, displays[0])
	}
	return selected, nil
}

func (desktop winDesktop) BeginControl(ctx context.Context, request ControlIndicatorRequest) (ControlLease, error) {
	if request.Mode != ControlObserving && request.Mode != ControlControlling {
		return nil, errors.New("invalid Golden Control mode")
	}
	if err := desktop.CheckCaptureSession(ctx); err != nil {
		return nil, err
	}
	target, err := goldenTarget(ctx, WorkWindow(ctx))
	if err != nil {
		return nil, err
	}
	displays, err := selectedGoldenDisplays(ctx, desktop, target)
	if err != nil {
		return nil, err
	}
	lease := &windowsGoldenLease{
		target: target, work: WorkWindow(ctx), displays: displays, updates: make(chan goldenPresentation, 1),
		mode: request.Mode, prompt: request.Prompt, vietnamese: request.Vietnamese, taskTitle: request.TaskTitle, stop: make(chan struct{}), done: make(chan struct{}), started: time.Now(),
	}
	ready := make(chan error, 1)
	go lease.run(ctx, displays, ready)
	select {
	case err := <-ready:
		if err != nil {
			<-lease.done
			return nil, err
		}
		return lease, nil
	case <-ctx.Done():
		_ = lease.Close()
		return nil, ctx.Err()
	}
}

func (l *windowsGoldenLease) run(ctx context.Context, displays []Display, ready chan<- error) {
	defer close(l.done)
	if l.closed.Load() {
		ready <- context.Canceled
		return
	}
	// Displays reports physical pixels. Pin this new goroutine in the same
	// per-monitor V2 context through creation, painting, hit testing and teardown.
	end, err := beginWindows(ctx)
	if err != nil {
		ready <- err
		return
	}
	defer end()
	thread, _, _ := goldenGetCurrentThreadID.Call()
	l.threadID.Store(uint32(thread))
	if l.closed.Load() {
		ready <- context.Canceled
		return
	}
	if err := ensureGoldenClass(); err != nil {
		ready <- err
		return
	}
	if l.closed.Load() {
		ready <- context.Canceled
		return
	}
	l.reducedMotion = !goldenAnimationsEnabled()
	if err := l.createWindows(displays); err != nil {
		l.cleanup()
		ready <- err
		return
	}
	if l.closed.Load() {
		l.cleanup()
		ready <- context.Canceled
		return
	}
	ready <- nil
	var message goldenMessage
	for {
		result, _, callErr := goldenGetMessage.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
		if int32(result) == -1 {
			_ = callErr
			break
		}
		if result == 0 {
			break
		}
		if message.HWND == 0 && message.Message == goldenRefresh {
			select {
			case update := <-l.updates:
				update.ack <- l.paintPresentation(update)
			default:
			}
			continue
		}
		goldenTranslateMessage.Call(uintptr(unsafe.Pointer(&message)))
		goldenDispatchMessage.Call(uintptr(unsafe.Pointer(&message)))
	}
	if !l.closed.Load() {
		select {
		case <-l.stop: // its Stop button or key
		default:
			l.lost.Store(true)
		}
		l.stopNow()
	}
	l.cleanup()
}

func (l *windowsGoldenLease) createWindows(displays []Display) error {
	for _, display := range displays {
		m := badgeBounds(display.Bounds)
		// A tiny hidden probe becomes the badge itself after DPI selection.
		hwnd, err := l.newPopup(image.Rect(m.Min.X+1, m.Min.Y+1, m.Min.X+3, m.Min.Y+3))
		if err != nil {
			return err
		}
		dpi, _, _ := goldenGetDPIForWindow.Call(hwnd)
		brush, err := newBadge(int(dpi))
		if err != nil {
			return err
		}
		g, ok := goldenLayoutFor(m, int(dpi))
		if l.prompt != nil {
			g, ok = goldenPromptLayout(m, int(dpi), l.prompt.prompt, brush)
		}
		if !ok {
			return ErrUnavailable
		}
		pid := windows.GetCurrentProcessId()
		brush.vietnamese = l.vietnamese
		if on, known := badgeTransparency(); known {
			brush.setSolid(!on)
		}
		if l.prompt != nil && !brush.promptFits(l.prompt.prompt, g) {
			return ErrUnavailable
		}
		state := &goldenWindowState{layout: g, brush: brush, dpi: int(dpi), lease: l, promptChoice: -2, promptHover: -2,
			registration: goldenRegistration{hwnd: hwnd, pid: int(pid), windowID: windowHandleID(hwnd, pid, uintptr(l.threadID.Load()))}}
		goldenStates.Store(hwnd, state)
		if len(l.windows) == 1 {
			l.started = time.Now()
		}
		if err := l.drawBadge(hwnd, state); err != nil {
			return err
		}
		b := g.chip
		if ok, _, e := goldenSetWindowPos.Call(hwnd, goldenHWND_TOPMOST, uintptr(b.Min.X), uintptr(b.Min.Y), uintptr(b.Dx()), uintptr(b.Dy()), goldenSWP_NOACTIVATE|goldenSWP_SHOWWINDOW); ok == 0 {
			return e
		}
		monitor, _, _ := goldenMonitorFromWindow.Call(hwnd, 0)
		var info monitorInfo
		info.size = uint32(unsafe.Sizeof(info))
		found, _, _ := getMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info)))
		visible, _, _ := goldenVisible.Call(hwnd)
		var affinity uint32
		if ok, _, _ := goldenGetDisplayAffinity.Call(hwnd, uintptr(unsafe.Pointer(&affinity))); ok != 0 && affinity != 0 {
			return ErrUnavailable
		}
		if found == 0 || visible == 0 || windows.UTF16ToString(info.device[:]) != display.ID || info.monitor.image() != m || goldenBounds(hwnd) != b {
			return ErrUnavailable
		}
		if l.prompt == nil && badgeCanUseAcrylic() {
			state.attachGlass(hwnd)
			if state.glass != 0 {
				if err := l.drawBadge(hwnd, state); err != nil {
					return err
				}
			}
		}
		if id, _, _ := goldenSetTimer.Call(hwnd, 1, 16, 0); id == 0 {
			return ErrUnavailable
		}
	}
	if len(l.windows) == 0 {
		return ErrUnavailable
	}
	if result, _, _ := goldenRegisterHotKey.Call(l.windows[0], goldenHotkeyID, goldenMOD_CONTROL|goldenMOD_ALT|goldenMOD_SHIFT|goldenMOD_NOREPEAT, goldenVK_F12); result != 0 {
		l.hotkeyRegistered = true
	}
	if goldenDWMFlush.Find() == nil {
		if hr, _, _ := goldenDWMFlush.Call(); int32(hr) < 0 {
			return fmt.Errorf("flush Golden Control: HRESULT %#x", uint32(hr))
		}
	}
	return nil
}

func goldenBounds(hwnd uintptr) image.Rectangle {
	var r winRect
	if ok, _, _ := goldenGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r))); ok == 0 {
		return image.Rectangle{}
	}
	return r.image()
}

func (l *windowsGoldenLease) newPopup(bounds image.Rectangle) (uintptr, error) {
	x, y, width, height := bounds.Min.X, bounds.Min.Y, bounds.Dx(), bounds.Dy()
	exStyle := uintptr(goldenWS_EX_TOPMOST | goldenWS_EX_TOOLWINDOW | goldenWS_EX_NOACTIVATE | goldenWS_EX_LAYERED)
	title := windows.StringToUTF16Ptr("Dotway Agent")
	hwnd, _, callErr := goldenCreateWindowEx.Call(
		exStyle, uintptr(unsafe.Pointer(goldenClassName)), uintptr(unsafe.Pointer(title)), goldenWS_POPUP,
		uintptr(int64(x)), uintptr(int64(y)), uintptr(width), uintptr(height), 0, 0, 0, 0,
	)
	if hwnd == 0 {
		return 0, fmt.Errorf("create Golden Control window: %w", callErr)
	}
	l.windows = append(l.windows, hwnd)
	awareness, _, _ := goldenGetAwareness.Call(hwnd)
	if equal, _, _ := goldenEqualAwareness.Call(awareness, ^uintptr(3)); equal == 0 { // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
		return 0, fmt.Errorf("%w: Golden Control requires per-monitor V2 windows", ErrUnavailable)
	}
	return hwnd, nil
}

func (l *windowsGoldenLease) cleanup() {
	l.mu.Lock()
	windowsList := append([]uintptr(nil), l.windows...)
	l.windows = nil
	hotkey := l.hotkeyRegistered
	l.hotkeyRegistered = false
	l.mu.Unlock()
	if len(windowsList) > 0 && hotkey {
		goldenUnregisterHotKey.Call(windowsList[0], goldenHotkeyID)
	}
	for _, hwnd := range windowsList {
		goldenKillTimer.Call(hwnd, 1)
	}
	for i := len(windowsList) - 1; i >= 0; i-- {
		if raw, ok := goldenStates.Load(windowsList[i]); ok {
			raw.(*goldenWindowState).dropGlass()
		}
		goldenStates.Delete(windowsList[i])
		goldenDestroyWindow.Call(windowsList[i])
	}
}

// Kept injectable by the native test harness only; production always reads OS preferences.
var goldenAnimationsEnabled = func() bool {
	var enabled int32 = 1
	result, _, _ := goldenSystemParametersInfo.Call(goldenSPI_GETCLIENTAREAANIMATION, 0, uintptr(unsafe.Pointer(&enabled)), 0)
	return result == 0 || enabled != 0
}

func goldenColor(r, g, b byte) uintptr { return uintptr(uint32(r) | uint32(g)<<8 | uint32(b)<<16) }

func goldenFill(hdc uintptr, rect goldenRect, r, g, b byte) bool {
	brush, _, _ := goldenCreateSolidBrush.Call(goldenColor(r, g, b))
	if brush == 0 {
		return false
	}
	ok, _, _ := goldenUser32FillRect.Call(hdc, uintptr(unsafe.Pointer(&rect)), brush)
	goldenDeleteObject.Call(brush)
	return ok != 0
}

// PresentationCurrent compares the application root and physical monitor
// layout. beginWindows fails when the interactive desktop/session is lost.
func (l *windowsGoldenLease) PresentationCurrent(ctx context.Context) bool {
	w, ok := l.foregroundOnLeasedDisplays(ctx)
	return ok && sameIndicatorScope(l.target, w)
}

// Follow and PresentationCurrent are serialized by the caller's pool lock.
func (l *windowsGoldenLease) Follow(ctx context.Context) bool {
	w, ok := l.foregroundOnLeasedDisplays(ctx)
	if !ok || !sameIndicatorScope(w, w) {
		return false
	}
	l.target = w
	return true
}

func (l *windowsGoldenLease) foregroundOnLeasedDisplays(ctx context.Context) (Window, bool) {
	if l.closed.Load() || l.stopped.Load() {
		return Window{}, false
	}
	select {
	case <-l.done:
		return Window{}, false
	default:
	}
	w, err := goldenTarget(ctx, l.work)
	if err != nil {
		return Window{}, false
	}
	displays, err := selectedGoldenDisplays(ctx, winDesktop{}, w)
	return w, err == nil && slices.Equal(displays, l.displays)
}

const goldenRefresh = 0x8000 + 79

// Only the owning OS thread mutates visible presentation state. A wake-up
// carries no mode/text pointers: the queued, lease-owned update is authoritative.
func (l *windowsGoldenLease) sendPresentation(ctx context.Context, mode ControlMode, title *string, collapse bool) error {
	if mode != "" && mode != ControlObserving && mode != ControlControlling && mode != ControlStandby {
		return ErrUnavailable
	}
	update := goldenPresentation{mode: mode, title: title, collapsePrompt: collapse, ack: make(chan error, 1)}
	select {
	case l.updates <- update:
	default:
		return ErrUnavailable
	}
	if ok, _, _ := goldenPostThreadMessage.Call(uintptr(l.threadID.Load()), goldenRefresh, 0, 0); ok == 0 {
		return ErrUnavailable
	}
	select {
	case err := <-update.ack:
		return err
	case <-l.done:
		return ErrUnavailable
	case <-l.stop:
		return ErrLocalStop
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Second):
		return ErrUnavailable
	}
}

func (l *windowsGoldenLease) Present(ctx context.Context, mode ControlMode) error {
	return l.sendPresentation(ctx, mode, nil, false)
}

func (l *windowsGoldenLease) UpdateTask(ctx context.Context, title string) error {
	return l.sendPresentation(ctx, "", &title, false)
}

func (l *windowsGoldenLease) CollapsePrompt(ctx context.Context) error {
	title := ""
	return l.sendPresentation(ctx, ControlStandby, &title, true)
}

func (l *windowsGoldenLease) paintMode(mode ControlMode) error {
	return l.paintPresentation(goldenPresentation{mode: mode})
}

func (l *windowsGoldenLease) paintPresentation(update goldenPresentation) error {
	if l.closed.Load() || l.stopped.Load() {
		return ErrUnavailable
	}
	if update.mode != "" {
		l.mode = update.mode
		if update.mode == ControlStandby {
			l.waiting = time.Now()
		} else {
			l.waiting = time.Time{}
		}
	}
	if update.title != nil {
		l.taskTitle = *update.title
	}
	if update.collapsePrompt {
		if l.prompt == nil {
			return ErrUnavailable
		}
		result, ok := l.prompt.Result()
		if !ok || result.Status != PromptSelected {
			return ErrUnavailable
		}
		l.prompt = nil
		for _, hwnd := range l.windows {
			raw, ok := goldenStates.Load(hwnd)
			if !ok {
				return ErrUnavailable
			}
			st := raw.(*goldenWindowState)
			g, ok := goldenLayoutFor(st.layout.monitor, st.dpi)
			if !ok {
				return ErrUnavailable
			}
			previous := goldenBounds(hwnd)
			pos := g.clamp(image.Pt(previous.Min.X+(previous.Dx()-g.chip.Dx())/2, previous.Min.Y))
			g.chip = g.chip.Sub(g.chip.Min).Add(pos)
			st.layout = g
			st.promptChoice = -2
			st.promptHover = -2
			if err := l.drawBadge(hwnd, st); err != nil {
				return err
			}
			extent := g.chip.Size()
			if ok, _, err := goldenSetWindowPos.Call(hwnd, goldenHWND_TOPMOST, uintptr(pos.X), uintptr(pos.Y), uintptr(extent.X), uintptr(extent.Y), goldenSWP_NOACTIVATE|goldenSWP_SHOWWINDOW); ok == 0 {
				return err
			}
		}
	}
	for _, hwnd := range l.windows {
		raw, ok := goldenStates.Load(hwnd)
		if !ok {
			return ErrUnavailable
		}
		st := raw.(*goldenWindowState)
		visible, _, _ := goldenVisible.Call(hwnd)
		dpi, _, _ := goldenGetDPIForWindow.Call(hwnd)
		b := goldenBounds(hwnd)
		if visible == 0 || int(dpi) != st.dpi || b.Size() != st.layout.chip.Size() || !b.In(st.layout.monitor) {
			return ErrUnavailable
		}
		if err := l.drawBadge(hwnd, st); err != nil {
			return err
		}
	}
	if goldenDWMFlush.Find() == nil {
		if hr, _, _ := goldenDWMFlush.Call(); int32(hr) < 0 {
			return ErrUnavailable
		}
	}
	return nil
}
