package computer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// macOS decides about these permissions for the program that is responsible
// for a process. The background Agent is responsible for itself and for its
// children. A command that the App starts counts as the App, and one from a
// terminal as the terminal, so only the running Agent may ask for a state.
const (
	permissionProbeArg = "--internal-dotway-permission-probe"
	// macOS shows the question about the screen once per process.
	screenRequestArg = "--internal-dotway-screen-request"
)

type permissionAPI struct {
	screenAccess  func() bool
	requestScreen func() bool
	release       func(uintptr)
	fileURL       func(uintptr, *byte, int, bool) uintptr
	register      func(uintptr, bool) int32
}

var loadPermissions = sync.OnceValues(func() (*permissionAPI, error) {
	p := &permissionAPI{}
	for _, library := range []struct {
		name     string
		bindings map[string]any
	}{
		{"CoreGraphics", map[string]any{
			"CGPreflightScreenCaptureAccess": &p.screenAccess, "CGRequestScreenCaptureAccess": &p.requestScreen}},
		{"CoreFoundation", map[string]any{
			"CFRelease": &p.release, "CFURLCreateFromFileSystemRepresentation": &p.fileURL}},
		{"CoreServices", map[string]any{"LSRegisterURL": &p.register}},
	} {
		handle, err := purego.Dlopen("/System/Library/Frameworks/"+library.name+".framework/"+library.name, purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if err != nil {
			return nil, fmt.Errorf("%w: macOS %s framework is unavailable", ErrUnavailable, library.name)
		}
		symbol := func(name string) (uintptr, error) {
			address, err := purego.Dlsym(handle, name)
			if err != nil {
				return 0, fmt.Errorf("%w: macOS API %s is unavailable", ErrUnavailable, name)
			}
			return address, nil
		}
		for name, binding := range library.bindings {
			address, err := symbol(name)
			if err != nil {
				return nil, err
			}
			purego.RegisterFunc(binding, address)
		}
	}
	return p, nil
})

// loadPointer reads the constant that a framework exports at address.
func loadPointer(address uintptr) uintptr {
	return **(**uintptr)(unsafe.Pointer(&address))
}

func (p *permissionAPI) held() SystemPermissions {
	scope := PresentControlScope()
	return SystemPermissions{ScreenRecording: p.screenAccess(), Accessibility: scope != ControlNone, ControlScope: scope, ControlSetting: PresentControlSetting()}
}

func init() {
	if len(os.Args) != 2 || os.Args[1] != permissionProbeArg && os.Args[1] != screenRequestArg {
		return
	}
	p, err := loadPermissions()
	if err != nil {
		os.Exit(1)
	}
	if os.Args[1] == screenRequestArg {
		p.requestScreen()
		os.Exit(0)
	}
	if json.NewEncoder(os.Stdout).Encode(p.held()) != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// SystemPermissionsManaged reports whether this program is the Agent inside
// its own App bundle. This distinguishes a direct App reopen from a CLI invocation.
func SystemPermissionsManaged() bool {
	path, err := os.Executable()
	return err == nil && agentBundle(path) != ""
}

// HeldSystemPermissions is what this process may do now. macOS can keep the
// first answer about the screen until the process ends.
func HeldSystemPermissions() (SystemPermissions, error) {
	p, err := loadPermissions()
	if err != nil {
		return SystemPermissions{}, err
	}
	return p.held(), nil
}

// The separate probe can see a revocation before a long-lived process.
// It can veto a cached grant, never supply a missing live grant.
var latestProbe atomic.Pointer[SystemPermissions]

// ProbeSystemPermissions asks macOS in a new process, which cannot have an old
// answer. It opens no dialog and reads no pixel.
func ProbeSystemPermissions(ctx context.Context) (SystemPermissions, error) {
	path, err := os.Executable()
	if err != nil {
		return SystemPermissions{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, path, permissionProbeArg).Output()
	if err != nil {
		return SystemPermissions{}, fmt.Errorf("macOS permission probe: %w", err)
	}
	var state SystemPermissions
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&state); err != nil {
		return SystemPermissions{}, errors.New("macOS permission probe gave no answer")
	}
	latestProbe.Store(&state)
	return state, nil
}

// RequestSystemPermission asks macOS to present its own UI. It can also
// just list the requester in Settings. Only the person can grant access.
// It reports whether a dialog of macOS is open now: its button leads to the
// list, and a window over it would hide it.
func RequestSystemPermission(ctx context.Context, permission SystemPermission) (bool, error) {
	// macOS shows one such dialog at a time and drops what comes meanwhile.
	// Dotway would then be missing from the list.
	if pid := permissionDialog(ctx); pid != 0 && darwinActivateRunningApplication(pid) {
		if awaitPermissionDialog(ctx, false, 10*time.Second) {
			return true, nil
		}
	}
	if err := requestSystemPermission(ctx, permission); err != nil {
		return false, err
	}
	return awaitPermissionDialog(ctx, true, 2*time.Second), nil
}

// permissionDialog returns the process of an open permission dialog of macOS.
func permissionDialog(ctx context.Context) int32 {
	q, err := beginQuartz(ctx)
	if err != nil {
		return 0
	}
	items, err := q.cgWindows(ctx, cgWindowListOnScreenOnly|cgWindowListExcludeDesktopElements, false)
	if err != nil {
		return 0
	}
	for _, item := range items {
		if permissionDialogProcess(q.processPath(item.pid)) {
			return item.pid
		}
	}
	return 0
}

// awaitPermissionDialog waits until such a dialog is open, or closed, and
// returns what is true at the end.
func awaitPermissionDialog(ctx context.Context, open bool, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for {
		now := permissionDialog(ctx) != 0
		if now == open || !time.Now().Before(deadline) || wait(ctx, 100*time.Millisecond) != nil {
			return now
		}
	}
}

func requestSystemPermission(ctx context.Context, permission SystemPermission) error {
	p, err := loadPermissions()
	if err != nil {
		return err
	}
	p.registerBundle()
	switch permission {
	case PermissionScreenRecording:
		path, err := os.Executable()
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := exec.CommandContext(ctx, path, screenRequestArg).Run(); err != nil {
			return fmt.Errorf("macOS screen request: %w", err)
		}
	case PermissionAccessibility:
		a, err := loadTrust()
		if err != nil {
			return err
		}
		// Older systems understand only the prompt key. macOS 27.3+
		// accepts the all-apps target, but may only list us under +.
		target := uintptr(0)
		if a.singleApps() {
			target = a.allApplications
		}
		_, err = a.check(target, true)
		return err
	default:
		return errors.New("unknown macOS permission")
	}
	return nil
}

// registerBundle tells LaunchServices about the Agent bundle inside the App,
// so that System Settings finds its name and icon.
func (p *permissionAPI) registerBundle() {
	path, err := os.Executable()
	if err != nil {
		return
	}
	bundle := []byte(agentBundle(path))
	if len(bundle) == 0 {
		return
	}
	if url := p.fileURL(0, &bundle[0], len(bundle), true); url != 0 {
		p.register(url, true)
		p.release(url)
	}
}

// OpenSystemPermission opens the exact list in System Settings.
func OpenSystemPermission(ctx context.Context, permission SystemPermission) error {
	page := map[SystemPermission]string{
		PermissionScreenRecording: "Privacy_ScreenCapture",
		PermissionAccessibility:   "Privacy_Accessibility",
	}[permission]
	if page == "" {
		return errors.New("unknown macOS permission")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "/usr/bin/open", "x-apple.systempreferences:com.apple.preference.security?"+page).Run()
}
