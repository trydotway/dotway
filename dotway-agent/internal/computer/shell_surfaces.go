package computer

import (
	"context"
	"path/filepath"
	"strings"
)

// Shell surfaces are the desktop shell's own chrome: the Windows taskbar and
// the wallpaper/desktop-icon host, X11 dock/panel and desktop windows, and the
// macOS Dock with its desktop picture. On Linux and macOS, FR-045 keeps them
// masked unless the device owner chose to show them in scoped captures, and
// they take no input. On Windows they are windows of the owner like others.
type shellSurfacesKey struct{}

// Shell surface policy values reported by desktop.capabilities.
const (
	ShellSurfacesMasked  = "masked"
	ShellSurfacesVisible = "visible"
)

// WithShellSurfaces applies the local shell-surface policy to scoped captures
// made with ctx. The default, without this value, is masked.
func WithShellSurfaces(ctx context.Context, visible bool) context.Context {
	return context.WithValue(ctx, shellSurfacesKey{}, visible)
}

func shellSurfacesVisible(ctx context.Context) bool {
	visible, _ := ctx.Value(shellSurfacesKey{}).(bool)
	return visible
}

// windowsShellClasses are the top-level windows of the system Explorer that
// draw the taskbar (primary and secondary monitors) and the wallpaper with
// the desktop icons.
var windowsShellClasses = map[string]bool{
	"Shell_TrayWnd":          true,
	"Shell_SecondaryTrayWnd": true,
	"Progman":                true,
	"WorkerW":                true,
}

// windowsShellSurface accepts only a shell window class owned by the system
// Explorer (explorerScopeID is the scope of %SystemRoot%\explorer.exe), so a
// window that merely borrows a class name is not revealed.
func windowsShellSurface(class string, w Window, explorerScopeID string) bool {
	return windowsShellClasses[class] && explorerScopeID != "" && w.ScopeID == explorerScopeID &&
		w.PID > 0 && (!w.Elevated || w.Controllable)
}

// windowsProtectedName identifies Windows-owned authentication and secure
// consent surfaces. They are never valid application scopes, even when Windows
// happens to expose them on the interactive Default desktop (LockApp does this
// on current Windows 11 builds). Treating one as an ordinary window made RC8
// return an all-black protected frame as a successful observation.
func windowsProtectedName(name string) bool {
	switch strings.ToLower(name) {
	case "lockapp.exe", "logonui.exe", "winlogon.exe", "credentialuibroker.exe", "consent.exe":
		return true
	}
	return false
}

// x11ShellSurface accepts a window whose _NET_WM_WINDOW_TYPE is DOCK or
// DESKTOP and whose local owner was verified, excluding Dotway itself and
// root-owned clients.
func x11ShellSurface(dockOrDesktop bool, w Window) bool {
	if !dockOrDesktop || w.PID <= 0 || w.ScopeID == "" || w.Elevated {
		return false
	}
	return !dotwayProcessName(w.ProcessName)
}

const (
	darwinDockPath   = "/System/Library/CoreServices/Dock.app/Contents/MacOS/Dock"
	darwinFinderPath = "/System/Library/CoreServices/Finder.app/Contents/MacOS/Finder"
	// darwinDesktopIconLevel is CGWindowLevelForKey(kCGDesktopIconWindowLevelKey):
	// Finder's desktop-icon window. Finder browser windows are above it.
	darwinDesktopIconLevel = -2147483603
)

// darwinShellSurface accepts the Dock (its bar and, on macOS 13, the desktop
// picture) and Finder's desktop-icon layer, never Finder browser windows.
func darwinShellSurface(path string, layer int, pid, self int) bool {
	if pid <= 0 || pid == self {
		return false
	}
	switch path {
	case darwinDockPath:
		return true
	case darwinFinderPath:
		return layer <= darwinDesktopIconLevel
	default:
		return false
	}
}

// permissionDialogProcess names the program of macOS that asks the person about
// Accessibility and Screen Recording.
func permissionDialogProcess(path string) bool {
	return strings.EqualFold(filepath.Base(path), "universalAccessAuthWarn")
}

func dotwayProcessName(name string) bool {
	switch strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".exe") {
	case "dotway", "dotway-agent", "dotway-desktop":
		return true
	default:
		return false
	}
}
