package computer

import (
	"context"
	"debug/pe"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	getShellWindow = user32.NewProc("GetShellWindow")
	findWindow     = user32.NewProc("FindWindowW")
	postMessage    = user32.NewProc("PostMessageW")
)

func (winDesktop) ControlsShell() bool { return true }

// consoleProgram reads from the file whether Windows gives it a console.
func consoleProgram(path string) bool {
	file, err := pe.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	switch header := file.OptionalHeader.(type) {
	case *pe.OptionalHeader64:
		return header.Subsystem == pe.IMAGE_SUBSYSTEM_WINDOWS_CUI
	case *pe.OptionalHeader32:
		return header.Subsystem == pe.IMAGE_SUBSYSTEM_WINDOWS_CUI
	}
	return false
}

var errNeedsAdministrator = errors.New("this program only starts as administrator and Dotway does not run as one; a person at the computer has to start it")

// startWindowsProgram starts exactly this file, without arguments. A console
// program would inherit the closed input of the Agent and end at once, so the
// shell starts it with a console of its own.
func startWindowsProgram(path string) error {
	if consoleProgram(path) {
		home, _ := os.UserHomeDir()
		return shellOpenIn(path, home)
	}
	cmd := exec.Command(path)
	if err := cmd.Start(); err != nil {
		if errors.Is(err, windows.ERROR_ELEVATION_REQUIRED) {
			return errNeedsAdministrator
		}
		return errors.New("the application could not be launched")
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// OpenSystem implements SystemApps. The folder comes from Windows, never from
// the environment or the caller.
func (winDesktop) OpenSystem(ctx context.Context, name string, allow func(string) bool) (string, error) {
	app, ok := windowsSystemApps[windowsSystemName(name)]
	if !ok {
		return "", ErrAppNotFound
	}
	if allow == nil {
		return "", ErrScopeDenied
	}
	root, err := windows.GetSystemWindowsDirectory()
	if err != nil || root == "" {
		return "", ErrUnavailable
	}
	path := filepath.Join(root, app.path)
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		return "", ErrAppNotFound
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return "", err
	}
	defer end()
	id := windowsScopeID(path)
	if app.window == "explorer" {
		id = windowsExplorerScopeID()
	}
	if !allow(id) {
		return "", ErrScopeDenied
	}
	return id, startWindowsProgram(path)
}

// activateShell brings the desktop or the taskbar to the front.
func activateShell(ctx context.Context, place string, authorize func(Window) error) (Window, error) {
	class, _ := windows.UTF16PtrFromString("Shell_TrayWnd")
	tray, _, _ := findWindow.Call(uintptr(unsafe.Pointer(class)), 0)
	target := tray
	if place == "desktop" {
		target, _, _ = getShellWindow.Call()
	}
	if target == 0 || tray == 0 {
		return Window{}, fmt.Errorf("%w: Windows shows no %s", ErrUnavailable, place)
	}
	check := func(hwnd uintptr) (Window, error) {
		w, err := describeWindowsWindow(hwnd, true)
		if err != nil {
			return Window{}, err
		}
		if !w.ShellSurface {
			return Window{}, ErrUncontrollableWindow
		}
		if authorize != nil {
			err = authorize(w)
		}
		return w, err
	}
	if _, err := check(target); err != nil {
		return Window{}, err
	}
	if place == "desktop" {
		if front, _, _ := foregroundWindow.Call(); !desktopSurface(front) {
			postMessage.Call(tray, 0x111, 419, 0) // WM_COMMAND: minimize all windows
			if err := wait(ctx, 350*time.Millisecond); err != nil {
				return Window{}, errors.Join(ErrActivationEffect, err)
			}
		}
	}
	for deadline := time.Now().Add(1500 * time.Millisecond); time.Now().Before(deadline); {
		front, _, _ := foregroundWindow.Call()
		// The desktop is one window or the other, depending on the wallpaper.
		if front == target || place == "desktop" && desktopSurface(front) {
			w, err := check(front)
			if err != nil {
				return Window{}, errors.Join(ErrActivationEffect, err)
			}
			return w, nil
		}
		setForeground.Call(target)
		if err := wait(ctx, 50*time.Millisecond); err != nil {
			return Window{}, errors.Join(ErrActivationEffect, err)
		}
	}
	return Window{}, errors.Join(ErrActivationEffect, ErrActivationDenied)
}

func desktopSurface(hwnd uintptr) bool {
	class := windowsClassName(hwnd)
	return class == "Progman" || class == "WorkerW"
}

// frontWindow returns the window in front. After the last window closed there
// can be none for a while, and Windows leaves it so until someone clicks. Then
// the desktop gets the keyboard, as after that click.
func frontWindow() uintptr {
	for try := 0; try < 12; try++ {
		if hwnd, _, _ := foregroundWindow.Call(); hwnd != 0 {
			return hwnd
		}
		if try == 5 {
			if shell, _, _ := getShellWindow.Call(); shell != 0 {
				setForeground.Call(shell)
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	return 0
}

var (
	_ SystemApps   = winDesktop{}
	_ ShellDesktop = winDesktop{}
)
