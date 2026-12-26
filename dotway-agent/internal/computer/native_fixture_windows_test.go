package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

func verifyNativeIdentity() error {
	account := strings.TrimSpace(os.Getenv("DOTWAY_NATIVE_WINDOWS_ACCOUNT"))
	sid := strings.TrimSpace(os.Getenv("DOTWAY_NATIVE_WINDOWS_SID"))
	token := windows.GetCurrentProcessToken()
	u, err := token.GetTokenUser()
	if err != nil || u == nil || u.User.Sid == nil {
		return errors.New("cannot verify the Windows fixture process SID")
	}
	var name [256]uint16
	length := uint32(len(name))
	if err := windows.GetUserNameEx(2, &name[0], &length); err != nil {
		return errors.New("cannot verify the Windows fixture process account")
	}
	var elevation, returned uint32
	if err := windows.GetTokenInformation(token, windows.TokenElevation, (*byte)(unsafe.Pointer(&elevation)),
		uint32(unsafe.Sizeof(elevation)), &returned); err != nil || returned != uint32(unsafe.Sizeof(elevation)) {
		return errors.New("cannot verify the Windows fixture process elevation")
	}
	return verifyFixtureWindowsIdentity(account, sid, windows.UTF16ToString(name[:]), u.User.Sid.String(), elevation != 0)
}

func nativeConsent(ctx context.Context, allowed bool) error {
	var session uint32
	ok, _, err := kernel.NewProc("ProcessIdToSessionId").Call(uintptr(os.Getpid()), uintptr(unsafe.Pointer(&session)))
	if ok == 0 {
		return winError("ProcessIdToSessionId", err)
	}
	console, _, _ := kernel.NewProc("WTSGetActiveConsoleSessionId").Call()
	return verifyFixtureWindowsSession(allowed, session, uint32(console), func() error {
		return (winDesktop{}).CheckCaptureSession(ctx)
	})
}

func nativeClipboardEmpty(ctx context.Context) (bool, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return false, err
	}
	defer end()
	if err := winOpenClipboard(ctx, 0); err != nil {
		return false, err
	}
	defer closeClipboardW.Call()
	kernel.NewProc("SetLastError").Call(0)
	count, _, callErr := user32.NewProc("CountClipboardFormats").Call()
	if count == 0 && !errors.Is(callErr, windows.ERROR_SUCCESS) {
		return false, winError("CountClipboardFormats", callErr)
	}
	return count == 0, nil
}

func nativeClearClipboard(ctx context.Context, value string) error {
	// Windows releases the clipboard between the read and clear calls. The
	// native fixture must own an isolated user session for its entire lease.
	got, err := (winDesktop{}).ReadClipboard(ctx)
	if err != nil || got != value {
		return errors.New("clipboard changed outside the synthetic fixture")
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return err
	}
	defer end()
	if err := winOpenClipboard(ctx, 0); err != nil {
		return err
	}
	defer closeClipboardW.Call()
	ok, _, err := emptyClipboardW.Call()
	if ok == 0 {
		return winError("EmptyClipboard", err)
	}
	return nil
}

type fixtureWinClass struct {
	size, style                        uint32
	proc                               uintptr
	classExtra, windowExtra            int32
	instance, icon, cursor, background uintptr
	menu, name                         *uint16
	smallIcon                          uintptr
}

type fixtureWinPoint struct{ X, Y int32 }

type fixtureWinMessage struct {
	window         uintptr
	message        uint32
	wParam, lParam uintptr
	time           uint32
	point          fixtureWinPoint
	private        uint32
}

type fixtureWindowsState struct {
	click  image.Point
	text   []uint16
	events []nativeEvent
}

var fixtureWindows fixtureWindowsState

func fixtureWindowProc(hwnd uintptr, message uint32, wparam, lparam uintptr) uintptr {
	const wmLeftButtonDown, wmChar, wmCommand = 0x201, 0x102, 0x111
	switch message {
	case wmCommand:
		if wparam&0xffff == fixtureUIAButtonID && (wparam>>16)&0xffff == 0 { // BN_CLICKED
			fixtureWindows.events = append(fixtureWindows.events, nativeEvent{Kind: "invoked"})
			return 0
		}
		result, _, _ := user32.NewProc("DefWindowProcW").Call(hwnd, uintptr(message), wparam, lparam)
		return result
	case wmLeftButtonDown:
		point := image.Pt(int(int16(lparam)), int(int16(lparam>>16)))
		if point != fixtureWindows.click {
			fixtureWindows.events = append(fixtureWindows.events, nativeEvent{Kind: "extra_input"})
		} else {
			fixtureWindows.events = append(fixtureWindows.events, nativeEvent{Kind: "click"})
		}
		return 0
	case wmChar:
		fixtureWindows.text = append(fixtureWindows.text, uint16(wparam))
		text := string(utf16.Decode(fixtureWindows.text))
		if os.Getenv(nativePerfMode) == "1" {
			switch {
			case text == nativePerfScript:
				fixtureWindows.events = append(fixtureWindows.events, nativeEvent{Kind: "perf_typed"})
				fixtureWindows.text = fixtureWindows.text[:0]
			case !strings.HasPrefix(nativePerfScript, text):
				fixtureWindows.events = append(fixtureWindows.events, nativeEvent{Kind: "extra_input"})
			}
			return 0
		}
		switch {
		case text == fixtureScript:
			fixtureWindows.events = append(fixtureWindows.events, nativeEvent{Kind: "typed"})
		case text == fixtureScript+"!":
			fixtureWindows.events = append(fixtureWindows.events, nativeEvent{Kind: "cancel_started"})
		case !strings.HasPrefix(fixtureScript, text):
			fixtureWindows.events = append(fixtureWindows.events, nativeEvent{Kind: "extra_input"})
		}
		return 0
	default:
		result, _, _ := user32.NewProc("DefWindowProcW").Call(hwnd, uintptr(message), wparam, lparam)
		return result
	}
}

func runNativeWindow(title string, stop <-chan struct{}, emit func(any) error) error {
	end, err := beginWindows(context.Background())
	if err != nil {
		return err
	}
	defer end()

	className, _ := windows.UTF16PtrFromString("DotwayNativeFixture")
	winTitle, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return err
	}
	instance, _, err := kernel.NewProc("GetModuleHandleW").Call(0)
	if instance == 0 {
		return winError("GetModuleHandleW", err)
	}
	brush, _, err := gdi32.NewProc("CreateSolidBrush").Call(0x0021c822)
	if brush == 0 {
		return winError("CreateSolidBrush", err)
	}
	defer deleteGDIObject.Call(brush)
	reg := fixtureWinClass{proc: windows.NewCallback(fixtureWindowProc), instance: instance, background: brush, name: className}
	reg.size = uint32(unsafe.Sizeof(reg))
	id, _, err := user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&reg)))
	if id == 0 {
		return winError("RegisterClassExW", err)
	}
	defer user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(className)), instance)

	desktop := virtualWindowsBounds()
	width, height := 360, 235
	if os.Getenv(nativePerfMode) == "1" {
		// NFR-001 measures a frame with a 1456 px long edge. Keep the
		// synthetic fixture inside smaller displays instead of clipping it.
		width = min(1456, max(360, desktop.Dx()-130))
		height = min(900, max(235, desktop.Dy()-130))
	}
	// WS_EX_TOPMOST keeps the synthetic window above maximized windows that
	// re-raise themselves while the fixture runs.
	hwnd, _, err := createWindowW.Call(0x00000008, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(winTitle)),
		0x00ca0000, uintptr(desktop.Min.X+65), uintptr(desktop.Min.Y+65), uintptr(width), uintptr(height), 0, 0, instance, 0)
	if hwnd == 0 {
		return winError("CreateWindowExW", err)
	}
	defer destroyWindow.Call(hwnd)
	if os.Getenv(fixtureUIAMode) == "1" {
		if err := addFixtureUIAEdits(hwnd, instance); err != nil {
			return err
		}
	}
	if os.Getenv(fixtureUIAMode) == "1" && os.Getenv(fixtureUIAInvoke) == "1" {
		buttonClass, _ := windows.UTF16PtrFromString("BUTTON")
		label, _ := windows.UTF16PtrFromString(fixtureUIAButton)
		const childButton = 0x50010000 // WS_CHILD | WS_VISIBLE | WS_TABSTOP | BS_PUSHBUTTON
		button, _, callErr := createWindowW.Call(0, uintptr(unsafe.Pointer(buttonClass)), uintptr(unsafe.Pointer(label)),
			childButton, 180, 120, 150, 26, hwnd, fixtureUIAButtonID, instance, 0)
		if button == 0 {
			return winError("CreateWindowExW fixture button", callErr)
		}
	}
	user32.NewProc("ShowWindow").Call(hwnd, 5)
	user32.NewProc("UpdateWindow").Call(hwnd)
	user32.NewProc("SetForegroundWindow").Call(hwnd)

	var win winRect
	if ok, _, err := windowRect.Call(hwnd, uintptr(unsafe.Pointer(&win))); ok == 0 {
		return winError("GetWindowRect", err)
	}
	origin := fixtureWinPoint{}
	if ok, _, err := user32.NewProc("ClientToScreen").Call(hwnd, uintptr(unsafe.Pointer(&origin))); ok == 0 {
		return winError("ClientToScreen", err)
	}
	at := image.Pt(int(origin.X), int(origin.Y))
	fixtureWindows.click = image.Pt(160, 100)
	if err := emit(nativeEvent{Kind: "ready", Window: BoundsOf(win.image()),
		Region: BoundsOf(image.Rect(16, 16, 32, 32).Add(at)), Point: at.Add(fixtureWindows.click)}); err != nil {
		return err
	}

	peek := user32.NewProc("PeekMessageW")
	translate := user32.NewProc("TranslateMessage")
	dispatch := user32.NewProc("DispatchMessageW")
	// Wake as soon as a message arrives (at most 10 ms otherwise). UI
	// Automation reaches this window through cross-process WM_GETOBJECT
	// messages; pumping only on a 10 ms ticker made every UIA call wait and
	// the bounded 750 ms semantic walk time out on the Windows test host.
	msgWait := user32.NewProc("MsgWaitForMultipleObjectsEx")
	invalidateRect := user32.NewProc("InvalidateRect")
	updateFixtureWindow := user32.NewProc("UpdateWindow")
	const allInput, inputAvailable = 0x04FF, 0x0004 // QS_ALLINPUT, MWMO_INPUTAVAILABLE
	nextDXGIRepaint := time.Now()
	dxgiRepaintFor := 750 * time.Millisecond
	if raw := strings.TrimSpace(os.Getenv("DOTWAY_NATIVE_FIXTURE_DXGI_REPAINT_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms >= 0 && ms <= 60000 {
			dxgiRepaintFor = time.Duration(ms) * time.Millisecond
		}
	}
	dxgiRepaintUntil := time.Now().Add(dxgiRepaintFor)
	for {
		select {
		case <-stop:
			return nil
		default:
		}
		if os.Getenv("DOTWAY_NATIVE_FIXTURE_DXGI_CAPTURE") == "1" && time.Now().Before(dxgiRepaintUntil) && !time.Now().Before(nextDXGIRepaint) {
			// Desktop Duplication reports pointer-only frames separately from
			// desktop presents. Keep the synthetic known-color fixture repainting
			// during the opt-in DXGI qualification so the test proves real pixel
			// acquisition rather than depending on unrelated desktop activity.
			invalidateRect.Call(hwnd, 0, 1)
			updateFixtureWindow.Call(hwnd)
			nextDXGIRepaint = time.Now().Add(40 * time.Millisecond)
		}
		msgWait.Call(0, 0, 10, allInput, inputAvailable)
		for {
			var message fixtureWinMessage
			ok, _, _ := peek.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0, 1)
			if ok == 0 {
				break
			}
			if message.message == 0x12 {
				return fmt.Errorf("fixture message loop quit before requested cleanup")
			}
			translate.Call(uintptr(unsafe.Pointer(&message)))
			dispatch.Call(uintptr(unsafe.Pointer(&message)))
		}
		for _, event := range fixtureWindows.events {
			if err := emit(event); err != nil {
				return err
			}
		}
		fixtureWindows.events = fixtureWindows.events[:0]
	}
}
