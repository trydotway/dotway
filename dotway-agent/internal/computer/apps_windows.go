package computer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	enumWindows         = user32.NewProc("EnumWindows")
	isWindowVisible     = user32.NewProc("IsWindowVisible")
	isIconic            = user32.NewProc("IsIconic")
	getWindowOwner      = user32.NewProc("GetWindow")
	getWindowLongPtr    = user32.NewProc("GetWindowLongPtrW")
	getWindowTextLength = user32.NewProc("GetWindowTextLengthW")
	showWindow          = user32.NewProc("ShowWindow")
	setForeground       = user32.NewProc("SetForegroundWindow")
	bringToTop          = user32.NewProc("BringWindowToTop")
	shell32             = windows.NewLazySystemDLL("shell32.dll")
	shellExecute        = shell32.NewProc("ShellExecuteW")
)

type topWindow struct {
	hwnd uintptr
	pid  uint32
	tid  uintptr
	path string
}

type topWindowList struct {
	items     []topWindow
	truncated bool
}

var topWindowCallback = windows.NewCallback(func(hwnd uintptr, list *topWindowList) uintptr {
	if len(list.items) >= 256 {
		list.truncated = true
		return 0
	}
	if visible, _, _ := isWindowVisible.Call(hwnd); visible == 0 {
		return 1
	}
	if owner, _, _ := getWindowOwner.Call(hwnd, 4); owner != 0 { // GW_OWNER: skip owned dialogs
		return 1
	}
	exStyle, _, _ := getWindowLongPtr.Call(hwnd, ^uintptr(19)) // GWL_EXSTYLE = -20
	if exStyle&0x80 != 0 {                                     // WS_EX_TOOLWINDOW
		return 1
	}
	if n, _, _ := getWindowTextLength.Call(hwnd); n == 0 {
		return 1
	}
	var pid uint32
	tid, _, _ := windowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return 1
	}
	list.items = append(list.items, topWindow{hwnd: hwnd, pid: pid, tid: tid, path: processImagePath(pid)})
	return 1
})

// executableNames returns lowercase executable base names that identify an app.
func executableNames(app string) []string {
	app = windowsActivationName(app)
	names := []string{app}
	if !strings.HasSuffix(app, ".exe") {
		names = append(names, app+".exe")
	}
	if path, err := appPathsLookup(app); err == nil {
		names = append(names, strings.ToLower(filepathBase(path)))
	}
	return names
}

// Activate brings the topmost visible window of the selected application to
// the foreground and proves the change with GetForegroundWindow.
func (d winDesktop) Activate(ctx context.Context, target AppTarget) (Window, error) {
	return d.ActivateScoped(ctx, target, nil)
}

// elevatedInFront tells whether the program in front needs authority this
// Agent does not hold. An elevated app of the same verified owner/session is
// not a privilege boundary when the Agent itself is already elevated.
func elevatedInFront() bool {
	hwnd, _, _ := foregroundWindow.Call()
	var pid uint32
	if tid, _, _ := windowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid))); tid == 0 {
		return false
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer token.Close()
	return token.IsElevated() && !windowsOwnerAuthorizedTarget(pid, token)
}

// showContent makes a browser paint its page. A window that opened behind
// another one believes to be covered and stays dark in front too, until its
// place or its frame changes. Asking for the frame alone moves nothing.
func showContent(hwnd uintptr) {
	const noSize, noMove, noZOrder, noActivate, frameChanged, async = 0x1, 0x2, 0x4, 0x10, 0x20, 0x4000
	goldenSetWindowPos.Call(hwnd, 0, 0, 0, 0, 0, noSize|noMove|noZOrder|noActivate|frameChanged|async)
}

func (winDesktop) ActivateScoped(ctx context.Context, target AppTarget, authorize func(Window) error) (Window, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return Window{}, err
	}
	defer end()
	if place := windowsShellPlace(target.App); place != "" {
		return activateShell(ctx, place, authorize)
	}
	var list topWindowList
	if ok, _, _ := enumWindows.Call(topWindowCallback, uintptr(unsafe.Pointer(&list))); ok == 0 || list.truncated {
		return Window{}, ErrAppUnverifiable
	}
	var names []string
	if target.App != "" {
		names = executableNames(target.App)
	}
	matches := make([]topWindow, 0, 1)
	for _, w := range list.items {
		matched := false
		if target.WindowID != "" {
			matched = windowHandleID(w.hwnd, w.pid, w.tid) == target.WindowID
		} else if target.ScopeID != "" && w.path != "" {
			matched = windowsScopeID(w.path) == target.ScopeID
		} else if w.path != "" {
			base := strings.ToLower(filepathBase(w.path))
			for _, n := range names {
				if base == n {
					matched = true
					break
				}
			}
		}
		if matched {
			matches = append(matches, w)
		}
	}
	// Never choose between similarly named windows by z-order or title.
	// Keep the full scope and foreground rechecks for the selected HWND.
	if authorize != nil && len(matches) > 1 {
		return Window{}, errWindowsMultipleMatches
	}
	for _, w := range matches {
		check := func() (Window, error) {
			current, err := describeWindowsWindow(w.hwnd, true)
			if err != nil || current.WindowID != windowHandleID(w.hwnd, w.pid, w.tid) || (w.path != "" && current.ScopeID != windowsScopeID(w.path)) {
				return Window{}, ErrUncontrollableWindow
			}
			if authorize != nil {
				err = authorize(current)
			}
			return current, err
		}
		if _, err := check(); err != nil {
			return Window{}, err
		}
		dispatched := false
		uncertain := func(err error) error {
			if dispatched && err != nil {
				return errors.Join(ErrActivationEffect, err)
			}
			return err
		}
		if iconic, _, _ := isIconic.Call(w.hwnd); iconic != 0 {
			showWindow.Call(w.hwnd, 9) // SW_RESTORE
			dispatched = true
		}
		for attempt := 0; attempt < 2; attempt++ {
			if err := ctx.Err(); err != nil {
				return Window{}, uncertain(err)
			}
			if _, err := check(); err != nil {
				return Window{}, uncertain(err)
			}
			if attempt == 1 {
				ok, _, _ := bringToTop.Call(w.hwnd)
				dispatched = dispatched || ok != 0
			}
			ok, _, _ := setForeground.Call(w.hwnd)
			dispatched = dispatched || ok != 0
			// A window comes to the front within a few frames or not at all:
			// Windows refuses a background process. Go on to the next way soon,
			// the last one below waits long enough for a slow application.
			patience := 150 * time.Millisecond
			if ok == 0 {
				patience = 40 * time.Millisecond
			}
			deadline := time.Now().Add(patience)
			for time.Now().Before(deadline) {
				if current, _, _ := foregroundWindow.Call(); current == w.hwnd {
					showContent(w.hwnd)
					window, err := check()
					return window, uncertain(err)
				}
				if err := wait(ctx, 25*time.Millisecond); err != nil {
					return Window{}, uncertain(err)
				}
			}
		}

		// UI Automation SetFocus is a bounded fallback. It receives the
		// already resolved HWND and exact app/window identity; it never searches
		// for a different target. UIA unavailability preserves the ordinary
		// ACTIVATION_DENIED result, while scope/authorization changes fail closed.
		current, err := check()
		if err != nil {
			return Window{}, uncertain(err)
		}
		patience := time.Duration(0)
		if !elevatedInFront() { // then it only costs two seconds
			if err = focusWindowsUIA(ctx, w.hwnd, current, authorize); err == nil {
				dispatched, patience = true, 900*time.Millisecond
			} else if !errors.Is(err, ErrUnavailable) {
				return Window{}, uncertain(err)
			}
		}
		for _, last := range []bool{false, true} {
			if last {
				// Windows takes the front from an elevated program, like a tool for
				// remote support, for a window that is restored. Some programs
				// go to the tray instead, so all other ways come first.
				if _, err := check(); err != nil {
					return Window{}, uncertain(err)
				}
				showWindow.Call(w.hwnd, 6) // SW_MINIMIZE
				dispatched = true
				if err := wait(ctx, 60*time.Millisecond); err != nil {
					showWindow.Call(w.hwnd, 9)
					return Window{}, uncertain(err)
				}
				showWindow.Call(w.hwnd, 9) // SW_RESTORE
				patience = 900 * time.Millisecond
			}
			for deadline := time.Now().Add(patience); time.Now().Before(deadline); {
				if foreground, _, _ := foregroundWindow.Call(); foreground == w.hwnd {
					showContent(w.hwnd)
					window, checkErr := check()
					return window, uncertain(checkErr)
				}
				if waitErr := wait(ctx, 25*time.Millisecond); waitErr != nil {
					return Window{}, uncertain(waitErr)
				}
			}
		}
		return Window{}, uncertain(ErrActivationDenied)
	}
	if target.App != "" {
		// A running process is not enough: activation needs a visible
		// top-level window. Say so, so callers do not read "not installed".
		return Window{}, fmt.Errorf("no open top-level window of %q (it may be closed to the tray, minimized to another desktop or still starting): %w", target.App, ErrAppNotFound)
	}
	return Window{}, ErrAppNotFound
}

// ListWindows returns the visible, unowned, non-tool top-level windows that
// ActivateScoped can select, topmost first. A window that closes or cannot
// be described during enumeration is skipped. It sends no input.
func (winDesktop) ListWindows(ctx context.Context) ([]Window, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return nil, err
	}
	defer end()
	var list topWindowList
	if ok, _, _ := enumWindows.Call(topWindowCallback, uintptr(unsafe.Pointer(&list))); ok == 0 && !list.truncated {
		return nil, ErrAppUnverifiable
	}
	out := make([]Window, 0, len(list.items))
	for _, w := range list.items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		win, err := describeWindowsWindow(w.hwnd, true)
		if err != nil || win.WindowID != windowHandleID(w.hwnd, w.pid, w.tid) {
			continue
		}
		out = append(out, win)
	}
	return out, nil
}

// appPathsLookup resolves a registered executable through App Paths.
func appPathsLookup(app string) (string, error) {
	name := app
	if !strings.HasSuffix(strings.ToLower(name), ".exe") {
		name += ".exe"
	}
	for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		k, err := registry.OpenKey(root, `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\`+name, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		value, _, err := k.GetStringValue("")
		k.Close()
		if err != nil || value == "" {
			continue
		}
		if expanded, err := registry.ExpandString(value); err == nil {
			value = expanded
		}
		value = strings.Trim(value, `"`)
		if info, err := os.Stat(value); err == nil && !info.IsDir() {
			return value, nil
		}
	}
	return "", ErrAppNotFound
}

// startMenuShortcut finds "<app>.lnk" in the common and per-user Start Menu.
func startMenuShortcut(app string) (string, error) {
	want := strings.ToLower(app) + ".lnk"
	var roots []string
	if dir := os.Getenv("ProgramData"); dir != "" {
		roots = append(roots, filepath.Join(dir, `Microsoft\Windows\Start Menu\Programs`))
	}
	if dir := os.Getenv("APPDATA"); dir != "" {
		roots = append(roots, filepath.Join(dir, `Microsoft\Windows\Start Menu\Programs`))
	}
	errFound := errors.New("found")
	for _, root := range roots {
		var hit string
		rootDepth := strings.Count(root, string(filepath.Separator))
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() && strings.Count(path, string(filepath.Separator))-rootDepth > 3 {
				return filepath.SkipDir
			}
			if !d.IsDir() && strings.ToLower(d.Name()) == want {
				hit = path
				return errFound
			}
			return nil
		})
		if hit != "" {
			return hit, nil
		}
	}
	return "", ErrAppNotFound
}

// startMenuShortcutTarget resolves "<app>.lnk" in the Start Menu to the
// existing executable it points at.
func startMenuShortcutTarget(app string) (string, error) {
	lnk, err := startMenuShortcut(app)
	if err != nil {
		return "", err
	}
	f, err := os.Open(lnk)
	if err != nil {
		return "", ErrAppNotFound
	}
	data, err := io.ReadAll(io.LimitReader(f, maxShellLinkBytes+1))
	f.Close()
	if err != nil {
		return "", ErrAppNotFound
	}
	link, err := parseShellLink(data)
	if err != nil {
		return "", ErrAppNotFound
	}
	path := link.Path
	if path == "" && link.EnvPath != "" {
		if expanded, err := registry.ExpandString(link.EnvPath); err == nil {
			path = expanded
		}
	}
	path = filepath.Clean(strings.Trim(path, `"`))
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".exe") {
		return "", ErrAppNotFound
	}
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		return "", ErrAppNotFound
	}
	return path, nil
}

const maxStartAppsJSON = 512 << 10

// startAppsAUMIDLookup uses the Windows-supported StartLayout inventory only as
// the final resolver fallback. The script is fixed: caller text is never
// interpolated into a command. Matching and validation happen in Go.
func startAppsAUMIDLookup(ctx context.Context, app string) (string, error) {
	raw, err := readStartApps(ctx)
	if err != nil {
		return "", err
	}
	return parseStartAppsAUMID(app, raw)
}

func readStartApps(ctx context.Context) ([]byte, error) {
	root := strings.TrimSpace(os.Getenv("SystemRoot"))
	if root == "" {
		return nil, ErrUnavailable
	}
	powershell := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if info, err := os.Stat(powershell); err != nil || info.IsDir() {
		return nil, ErrUnavailable
	}
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	const script = `[Console]::OutputEncoding=[Text.UTF8Encoding]::new($false);$ErrorActionPreference='Stop';$apps=@(Get-StartApps | Select-Object Name,AppID);ConvertTo-Json -InputObject $apps -Compress`
	cmd := exec.CommandContext(probe, powershell, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	cmd.Stderr = io.Discard
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, ErrUnavailable
	}
	if err = cmd.Start(); err != nil {
		return nil, ErrUnavailable
	}
	raw, readErr := io.ReadAll(io.LimitReader(stdout, maxStartAppsJSON+1))
	waitErr := cmd.Wait()
	if probe.Err() != nil {
		return nil, ErrUnavailable
	}
	if readErr != nil || waitErr != nil || len(raw) > maxStartAppsJSON {
		return nil, ErrAppUnverifiable
	}
	return raw, nil
}

func shellOpenInstalledItem(value string, aumid bool) error {
	if aumid {
		if !validWindowsAppID(value) {
			return ErrAppUnverifiable
		}
		value = `shell:AppsFolder\` + value
	}
	return shellOpenIn(value, "")
}

// shellOpenIn starts it in a folder, or in that of the Agent.
func shellOpenIn(value, folder string) error {
	verb, _ := windows.UTF16PtrFromString("open")
	file, err := windows.UTF16PtrFromString(value)
	if err != nil {
		return ErrAppUnverifiable
	}
	var in *uint16
	if folder != "" {
		if in, err = windows.UTF16PtrFromString(folder); err != nil {
			return ErrAppUnverifiable
		}
	}
	r, _, _ := shellExecute.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), 0, uintptr(unsafe.Pointer(in)), 1)
	if r <= 32 {
		return errors.New("ShellExecute failed to open the installed application")
	}
	return nil
}

// OpenApp launches an installed application resolved from App Paths, a Start
// Menu shortcut, or an AppsFolder AppID/AUMID. The caller supplies only a
// display name; no caller path or shell string is executed.
func (winDesktop) OpenApp(ctx context.Context, app string) error {
	appTarget, err := resolveWindowsApp(ctx, app, appPathsLookup, startMenuShortcut, func(name string) (string, error) {
		return startAppsAUMIDLookup(ctx, name)
	})
	if err != nil {
		return err
	}
	if !appTarget.shortcut && !appTarget.aumid {
		cmd := exec.Command(appTarget.path)
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
		return nil
	}
	return shellOpenInstalledItem(appTarget.path, appTarget.aumid)
}

// OpenScoped launches the exact executable of an installed application,
// resolved from App Paths or, failing that, from the target of a Start Menu
// shortcut. The executable itself is started — never the shortcut, its
// arguments or a shell verb — so the scope identity checked before launch is
// the identity its window carries. Packaged apps go through OpenPackaged.
// An application that cannot be resolved is APP_NOT_FOUND, not a scope denial.
func (winDesktop) OpenScoped(ctx context.Context, app string, allow func(string) bool) (string, error) {
	if allow == nil {
		return "", ErrScopeDenied
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return "", err
	}
	defer end()
	target, err := resolveWindowsApp(ctx, app, appPathsLookup, startMenuShortcutTarget, nil)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(target.path) || !strings.EqualFold(filepath.Ext(target.path), ".exe") {
		return "", ErrAppNotFound
	}
	id := windowsScopeID(target.path)
	if !allow(id) {
		return "", ErrScopeDenied
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return id, startWindowsProgram(target.path)
}
