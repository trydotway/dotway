package computer

import (
	"context"
	"errors"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	findWindowEx     = user32.NewProc("FindWindowExW")
	processAppUserID = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetApplicationUserModelId")
	windowAttribute  = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmGetWindowAttribute")
)

// startApps keeps the list of installed apps for a moment: PowerShell needs
// about a second to write it.
var startApps struct {
	sync.Mutex
	raw []byte
	at  time.Time
}

func packagedAppLookup(ctx context.Context, app string) (string, error) {
	startApps.Lock()
	defer startApps.Unlock()
	if time.Since(startApps.at) > time.Minute {
		raw, err := readStartApps(ctx)
		if err != nil {
			return "", err
		}
		startApps.raw, startApps.at = raw, time.Now()
	}
	return parsePackagedApp(app, startApps.raw)
}

// cloaked tells whether Windows hides a window that counts as visible: a Store
// app that sleeps, or one on another virtual desktop. Opening the app shows it.
func cloaked(hwnd uintptr) bool {
	var state uint32
	code, _, _ := windowAttribute.Call(hwnd, 14, uintptr(unsafe.Pointer(&state)), 4) // DWMWA_CLOAKED
	return code == 0 && state != 0
}

// windowAppID returns the app ID Windows gave the process of a window. The
// frame of a Store app belongs to a host shared by all of them; the app itself
// owns the window inside.
func windowAppID(w topWindow) string {
	pid := w.pid
	if windowsClassName(w.hwnd) == "ApplicationFrameWindow" {
		class, _ := windows.UTF16PtrFromString("Windows.UI.Core.CoreWindow")
		inside, _, _ := findWindowEx.Call(w.hwnd, 0, uintptr(unsafe.Pointer(class)), 0)
		if inside == 0 {
			return "" // asleep or closed
		}
		if tid, _, _ := windowThreadProcess.Call(inside, uintptr(unsafe.Pointer(&pid))); tid == 0 {
			return ""
		}
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(process)
	var id [512]uint16
	size := uint32(len(id))
	if code, _, _ := processAppUserID.Call(uintptr(process), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&id[0]))); code != 0 {
		return ""
	}
	return windows.UTF16ToString(id[:])
}

// storeContent tells whether child is, or is inside, the app that Windows shows
// in the frame root. See storeWindow.
func storeContent(root, child uintptr) bool {
	s := storeWindow{frameClass: windowsClassName(root)}
	if s.frameClass != "ApplicationFrameWindow" {
		return false
	}
	inner := child
	for range 32 {
		parent, _, _ := getAncestor.Call(inner, 1) // GA_PARENT
		if parent == 0 {
			return false
		}
		if parent == root {
			break
		}
		inner = parent
	}
	var framePID, innerPID, childPID uint32
	windowThreadProcess.Call(root, uintptr(unsafe.Pointer(&framePID)))
	windowThreadProcess.Call(inner, uintptr(unsafe.Pointer(&innerPID)))
	windowThreadProcess.Call(child, uintptr(unsafe.Pointer(&childPID)))
	s.innerClass = windowsClassName(inner)
	s.framePath, s.innerPath = processImagePath(framePID), processImagePath(innerPID)
	s.samePID = innerPID != 0 && childPID == innerPID
	s.system, _ = windows.GetSystemWindowsDirectory()
	s.programs, _ = windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	return s.content()
}

func packagedWindows(ctx context.Context, id string) ([]topWindow, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return nil, err
	}
	defer end()
	var list topWindowList
	if ok, _, _ := enumWindows.Call(topWindowCallback, uintptr(unsafe.Pointer(&list))); ok == 0 || list.truncated {
		return nil, ErrAppUnverifiable
	}
	var found []topWindow
	for _, w := range list.items {
		if sameAppID(windowAppID(w), id) && !cloaked(w.hwnd) {
			found = append(found, w)
		}
	}
	return found, nil
}

// OpenPackaged implements PackagedApps. Only the app ID from the list of
// installed apps goes to the shell, without arguments.
func (d winDesktop) OpenPackaged(ctx context.Context, app string, launch bool, authorize func(Window) error) (Window, bool, error) {
	id, err := packagedAppLookup(ctx, app)
	if err != nil {
		return Window{}, false, err
	}
	open, err := packagedWindows(ctx, id)
	if err != nil {
		return Window{}, false, err
	}
	switch {
	case len(open) > 1:
		return Window{}, false, errWindowsMultipleMatches
	case len(open) == 1:
		w, err := d.ActivateScoped(ctx, AppTarget{WindowID: windowHandleID(open[0].hwnd, open[0].pid, open[0].tid)}, authorize)
		return w, false, err
	case !launch:
		return Window{}, false, ErrAppNotFound
	}
	if err := shellOpenInstalledItem(id, true); err != nil {
		return Window{}, false, err
	}
	launched := time.Now()
	for {
		if err := wait(ctx, 100*time.Millisecond); err != nil {
			return Window{}, true, err
		}
		if open, err = packagedWindows(ctx, id); err != nil || len(open) == 0 {
			continue
		}
		w, err := d.ActivateScoped(ctx, AppTarget{WindowID: windowHandleID(open[0].hwnd, open[0].pid, open[0].tid)}, authorize)
		// The window of a Store app moves into its frame while it starts.
		if err == nil || errors.Is(err, ErrScopeDenied) && time.Since(launched) > 3*time.Second {
			return w, true, err
		}
	}
}

var _ PackagedApps = winDesktop{}
