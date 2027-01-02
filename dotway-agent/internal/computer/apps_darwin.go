package computer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/ebitengine/purego/objc"
)

const maxDarwinRunningApps = 512

func (d quartzDesktop) OpenApp(ctx context.Context, app string) error {
	_, err := d.LaunchApp(ctx, app)
	return err
}

func (quartzDesktop) OpenScoped(ctx context.Context, app string, allow func(string) bool) (string, error) {
	if allow == nil {
		return "", ErrScopeDenied
	}
	resolved, err := resolveDarwinApp(ctx, app, defaultDarwinAppConfig())
	if err != nil {
		return "", err
	}
	return launchApprovedApp(ctx, resolved, allow, launchDarwinBundle)
}

func (d quartzDesktop) Activate(ctx context.Context, target AppTarget) (Window, error) {
	return d.activateDarwin(ctx, target, nil)
}

func (d quartzDesktop) ActivateScoped(ctx context.Context, target AppTarget, authorize func(Window) error) (Window, error) {
	if authorize == nil {
		return Window{}, ErrScopeDenied
	}
	return d.activateDarwin(ctx, target, authorize)
}

func (d quartzDesktop) activateDarwin(ctx context.Context, target AppTarget, authorize func(Window) error) (Window, error) {
	q, err := beginQuartz(ctx)
	if err != nil {
		return Window{}, err
	}
	if !q.axTrusted() {
		return Window{}, fmt.Errorf("%w: macOS Accessibility permission is required", ErrUnavailable)
	}
	target, err = normalizeDarwinTarget(ctx, target)
	if err != nil {
		return Window{}, err
	}
	candidate, axWindow, err := q.findDarwinWindow(ctx, target)
	if err != nil {
		return Window{}, err
	}
	defer q.release(axWindow)
	if !candidate.Controllable {
		return Window{}, ErrUncontrollableWindow
	}
	if authorize != nil {
		if err := authorize(candidate); err != nil {
			return Window{}, err
		}
	}
	latest, err := q.describeDarwinAXWindow(ctx, axWindow, int32(candidate.PID), q.processPath(int32(candidate.PID)))
	if err != nil || !SameSemanticWindow(candidate, latest) {
		return Window{}, ErrScopeDenied
	}
	if authorize != nil {
		if err := authorize(latest); err != nil {
			return Window{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return Window{}, err
	}

	dispatched := false
	uncertain := func(err error) error {
		if dispatched && err != nil {
			return errors.Join(ErrActivationEffect, err)
		}
		return err
	}
	dispatched = true
	if !darwinActivateRunningApplication(int32(candidate.PID)) {
		return Window{}, uncertain(ErrActivationDenied)
	}
	if err := q.raiseAXWindow(axWindow); err != nil {
		return Window{}, uncertain(err)
	}

	deadline := time.Now().Add(900 * time.Millisecond)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return Window{}, uncertain(err)
		}
		current, err := d.ActiveWindow(ctx)
		if err == nil && SameSemanticWindow(candidate, current) {
			if authorize != nil {
				if err := authorize(current); err != nil {
					return Window{}, uncertain(err)
				}
			}
			return current, nil
		}
		if err := wait(ctx, 25*time.Millisecond); err != nil {
			return Window{}, uncertain(err)
		}
	}
	return Window{}, uncertain(ErrActivationDenied)
}

func normalizeDarwinTarget(ctx context.Context, target AppTarget) (AppTarget, error) {
	fields := 0
	if target.WindowID != "" {
		fields++
	}
	if target.ScopeID != "" {
		fields++
	}
	if target.App != "" {
		fields++
	}
	if fields != 1 {
		return AppTarget{}, ErrAppNotFound
	}
	if target.App == "" {
		return target, nil
	}
	resolved, err := resolveDarwinApp(ctx, target.App, defaultDarwinAppConfig())
	if err != nil {
		return AppTarget{}, err
	}
	return AppTarget{ScopeID: resolved.Identity}, nil
}

func darwinRunningPIDs(ctx context.Context) ([]int32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	runtime.LockOSThread()
	pool := objc.Send[objc.ID](objc.ID(objc.GetClass("NSAutoreleasePool")), objc.RegisterName("new"))
	defer func() {
		if pool != 0 {
			objc.Send[uintptr](pool, objc.RegisterName("drain"))
		}
		runtime.UnlockOSThread()
	}()
	workspaceClass := objc.ID(objc.GetClass("NSWorkspace"))
	if workspaceClass == 0 {
		return nil, fmt.Errorf("%w: NSWorkspace is unavailable", ErrUnavailable)
	}
	workspace := objc.Send[objc.ID](workspaceClass, objc.RegisterName("sharedWorkspace"))
	apps := objc.Send[objc.ID](workspace, objc.RegisterName("runningApplications"))
	if workspace == 0 || apps == 0 {
		return nil, fmt.Errorf("%w: running applications are unavailable", ErrUnavailable)
	}
	count := int(objc.Send[uintptr](apps, objc.RegisterName("count")))
	if count < 0 || count > maxDarwinRunningApps {
		return nil, fmt.Errorf("%w: running application count exceeds the bounded limit", ErrUnavailable)
	}
	out := make([]int32, 0, count)
	for i := 0; i < count; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		app := objc.Send[objc.ID](apps, objc.RegisterName("objectAtIndex:"), uintptr(i))
		if app == 0 {
			continue
		}
		pid := objc.Send[int32](app, objc.RegisterName("processIdentifier"))
		if pid > 0 {
			out = append(out, pid)
		}
	}
	return out, nil
}

func (q *quartzAPI) findDarwinWindow(ctx context.Context, target AppTarget) (Window, uintptr, error) {
	pids, err := darwinRunningPIDs(ctx)
	if err != nil {
		return Window{}, 0, err
	}
	missing := error(ErrAppNotFound)
	for _, pid := range pids {
		if err := ctx.Err(); err != nil {
			return Window{}, 0, err
		}
		path := q.processPath(pid)
		if path == "" || protectedDarwinProcess(path) || pid == int32(os.Getpid()) {
			continue
		}
		bundleID, err := q.runningAppBundleID(pid)
		if err != nil {
			continue
		}
		scopeID := DarwinAppScopeID(bundleID)
		if target.ScopeID != "" && target.ScopeID != scopeID {
			continue
		}
		app := q.makeAXApp(pid)
		if app == 0 {
			continue
		}
		var matched uintptr
		if target.WindowID == "" {
			var code int32
			if matched, code = q.readAttribute(app, "AXFocusedWindow"); code == axAppNotAllowed && target.ScopeID != "" {
				missing = ErrAppNotAllowed // it runs, but the person did not choose it
			}
			if matched == 0 {
				matched, _ = q.firstAXWindow(app)
			}
		} else {
			matched, _ = q.findAXWindowByID(ctx, app, pid, path, target.WindowID)
		}
		q.release(app)
		if matched == 0 {
			continue
		}
		window, err := q.describeDarwinAXWindow(ctx, matched, pid, path)
		if err != nil {
			q.release(matched)
			continue
		}
		if target.WindowID != "" && window.WindowID != target.WindowID {
			q.release(matched)
			continue
		}
		if target.ScopeID != "" && window.ScopeID != target.ScopeID {
			q.release(matched)
			continue
		}
		return window, matched, nil
	}
	return Window{}, 0, missing
}

func (q *quartzAPI) firstAXWindow(app uintptr) (uintptr, error) {
	windows := q.attribute(app, "AXWindows")
	if windows == 0 {
		return 0, nil
	}
	defer q.release(windows)
	count := q.arrayCount(windows)
	if count <= 0 {
		return 0, nil
	}
	if count > semanticMaxVisited {
		return 0, ErrUnavailable
	}
	window := q.arrayValue(windows, 0)
	if window == 0 {
		return 0, nil
	}
	return q.retain(window), nil
}

func (q *quartzAPI) findAXWindowByID(ctx context.Context, app uintptr, pid int32, path, windowID string) (uintptr, error) {
	windows := q.attribute(app, "AXWindows")
	if windows == 0 {
		return 0, nil
	}
	defer q.release(windows)
	count := q.arrayCount(windows)
	if count < 0 || count > semanticMaxVisited {
		return 0, ErrUnavailable
	}
	for i := 0; i < count; i++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		ref := q.arrayValue(windows, i)
		if ref == 0 {
			continue
		}
		id, _, _, err := q.darwinAXWindowIdentity(ctx, ref, pid)
		if err == nil && id == windowID {
			return q.retain(ref), nil
		}
	}
	return 0, nil
}

// darwinAXWindowIdentity names a window and returns what it was named from.
func (q *quartzAPI) darwinAXWindowIdentity(ctx context.Context, window uintptr, pid int32) (string, darwinCGWindow, string, error) {
	fail := func(err error) (string, darwinCGWindow, string, error) { return "", darwinCGWindow{}, "", err }
	if window == 0 || pid <= 0 {
		return fail(ErrUncontrollableWindow)
	}
	var actualPID int32
	if q.axPID(window, &actualPID) != 0 || actualPID != pid {
		return fail(ErrScopeDenied)
	}
	bounds, err := q.axBounds(window)
	if err != nil || bounds.Empty() {
		return fail(ErrUncontrollableWindow)
	}
	cg, title, err := q.corroborateAXWindow(ctx, window, pid, bounds)
	if err != nil {
		return fail(err)
	}
	if cg.number == 0 {
		return fail(ErrWindowChanging)
	}
	hash := uint64(q.cfHash(window))
	identifier, _ := q.axString(window, "AXIdentifier", SemanticMaxLabelBytes)
	id := darwinAXWindowID(pid, cg.number, hash, identifier)
	if id == "" {
		return fail(ErrUncontrollableWindow)
	}
	if darwinBoundsClose(cg.bounds, bounds) {
		cg.bounds = bounds
		restingWindows.learn(pid, hash, cg.number)
	}
	return id, cg, title, nil
}

func (q *quartzAPI) describeDarwinAXWindow(ctx context.Context, window uintptr, pid int32, path string) (Window, error) {
	if window == 0 || pid <= 0 || path == "" {
		return Window{}, ErrUncontrollableWindow
	}
	bundleID, err := q.runningAppBundleID(pid)
	if err != nil {
		return Window{}, ErrAppUnverifiable
	}
	id, cg, title, err := q.darwinAXWindowIdentity(ctx, window, pid)
	if err != nil {
		return Window{}, err
	}
	refusal := ""
	switch {
	case pid == int32(os.Getpid()) || dotwayProcessName(filepath.Base(path)):
		refusal = RefusedDotway
	case passwordManager(filepath.Base(path)):
		refusal = RefusedPasswordManager
	}
	return Window{
		Refusal:      refusal,
		ShellSurface: path == darwinFinderPath,
		Bounds:       BoundsOf(cg.bounds),
		Title:        title,
		WindowID:     id,
		cgNumber:     cg.number,
		RootOwnerID:  windowIdentity("darwin-app", strconv.FormatInt(int64(pid), 10), path, strings.ToLower(bundleID)),
		ScopeID:      DarwinAppScopeID(bundleID),
		PID:          int(pid),
		ProcessName:  filepath.Base(path),
		Controllable: pid != int32(os.Getpid()) && !protectedDarwinProcess(path),
	}, nil
}

func darwinActivateRunningApplication(pid int32) bool {
	if pid <= 0 {
		return false
	}
	runtime.LockOSThread()
	pool := objc.Send[objc.ID](objc.ID(objc.GetClass("NSAutoreleasePool")), objc.RegisterName("new"))
	defer func() {
		if pool != 0 {
			objc.Send[uintptr](pool, objc.RegisterName("drain"))
		}
		runtime.UnlockOSThread()
	}()
	class := objc.ID(objc.GetClass("NSRunningApplication"))
	if class == 0 {
		return false
	}
	app := objc.Send[objc.ID](class, objc.RegisterName("runningApplicationWithProcessIdentifier:"), pid)
	if app == 0 {
		return false
	}
	const activateIgnoringOtherApps = uintptr(1 << 1)
	return objc.Send[bool](app, objc.RegisterName("activateWithOptions:"), activateIgnoringOtherApps)
}

func (q *quartzAPI) raiseAXWindow(window uintptr) error {
	if window == 0 || q.axPerformAction == nil {
		return ErrActivationDenied
	}
	action := q.cfString("AXRaise")
	if action == 0 {
		return ErrActivationDenied
	}
	defer q.release(action)
	if code := q.axPerformAction(window, action); code != 0 {
		return ErrActivationDenied
	}
	return nil
}

var _ AppController = quartzDesktop{}
var _ ScopedApps = quartzDesktop{}
