package tools

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"time"

	"dotway.dev/agent/internal/computer"
)

// controlsShell tells whether shortcuts of the system may be sent here.
func (v *visionRuntime) controlsShell() bool {
	shell, ok := v.backend.(computer.ShellDesktop)
	return ok && shell.ControlsShell()
}

// parseKeys also knows the Windows key alone, which opens Start.
func parseKeys(keys string) (computer.KeyChord, error) {
	if runtime.GOOS == "windows" {
		switch strings.ToLower(strings.TrimSpace(keys)) {
		case "win", "windows", "super", "meta", "start":
			return computer.KeyChord{Mods: computer.ModCtrl, Key: "escape"}, nil
		}
	}
	return computer.ParseKeyChord(keys)
}

const (
	systemKeyPatience = 1500 * time.Millisecond // Run and Start take a moment
	systemKeyQuiet    = 700 * time.Millisecond  // a shortcut that changes no window, like win+up
	newWindowPaint    = 350 * time.Millisecond
)

// followSystemKey takes over the window that a shortcut of Windows brought to
// the front. It has to be controllable like any other, or the batch stops.
func (r *v2Run) followSystemKey(i int, before computer.Window, started time.Time) bool {
	sent := time.Now()
	var last computer.Window
	for {
		w, err := r.v.backend.ActiveWindow(r.ctx)
		if err == nil && w.WindowID != before.WindowID {
			if w.WindowID == last.WindowID && r.v.checkScope(r.ctx, w) == nil {
				r.takeOver(i, w)
				return true
			}
			last = w
		}
		waited := time.Since(sent)
		if err == nil && w.WindowID == before.WindowID && waited > systemKeyQuiet {
			return true
		}
		if waited > systemKeyPatience {
			if err == nil {
				err = r.v.checkScope(r.ctx, w)
			}
			if err == nil {
				r.takeOver(i, w)
				return true
			}
			r.receipt(i)["focus_after"] = scopeSafeWindow(last, false)
			r.stop(i, phaseFocusMoved, "stopped", desktopScopeCode(err, "FOCUS_MOVED"), err, started)
			return false
		}
		if err := sleepCtx(r.ctx, 60*time.Millisecond); err != nil {
			r.stop(i, phaseUnknown, "outcome_unknown", ctxCode(err), err, started)
			return false
		}
	}
}

func (r *v2Run) takeOver(i int, w computer.Window) {
	r.v.invalidateFrame()
	r.adopt(w)
	r.baseline = settleSample{}
	r.receipt(i)["followed_window"] = true
}

// leavesForShell brings the taskbar to the front, or else the desktop, if the
// batch starts with a shortcut of Windows and the window in front refuses keys
// because of its rights. A sign-in or consent window is never left that way.
func (r *v2Run) leavesForShell(err error) bool {
	keys, _ := r.actions[0]["keys"].(string)
	chord, bad := parseKeys(keys)
	reason, _, refused := refusalOf(err)
	if bad != nil || !followsSystem(chord) || !r.v.controlsShell() || !refused ||
		reason != computer.RefusedAdministrator && reason != computer.RefusedSystem ||
		r.opts.expectedScope != "" || r.opts.expectedWindow != nil {
		return false
	}
	ctl, ok := r.v.backend.(computer.ScopedApps)
	if !ok {
		return false
	}
	for _, place := range []string{"taskbar", "desktop"} {
		w, err := ctl.ActivateScoped(r.ctx, computer.AppTarget{App: place}, func(w computer.Window) error { return r.v.checkScope(r.ctx, w) })
		if err == nil {
			r.v.invalidateFrame()
			r.adopt(w)
			return true
		}
	}
	return false
}

// followShell continues in the window that the shell opened: a folder from the
// desktop, a program from Run or Start. From any other program a new window in
// front still stops the batch.
func (r *v2Run) followShell(i int, w computer.Window) bool {
	if !r.haveWin || r.opts.expectedScope != "" || !computer.ShellWindow(r.scopeWin) {
		return false
	}
	// The new window may still be on its way to the front.
	for try := 0; try < 12; try++ {
		if w.WindowID != "" && r.v.checkScope(r.ctx, w) == nil {
			r.takeOver(i, w)
			// It is there before it is painted.
			if sleepCtx(r.ctx, newWindowPaint) == nil {
				_, _ = r.v.settle(r.ctx, r.inScope, settleSample{}, r.opts.settle)
			}
			return true
		}
		if sleepCtx(r.ctx, 100*time.Millisecond) != nil {
			return false
		}
		var err error
		if w, err = r.v.backend.ActiveWindow(r.ctx); err != nil {
			w = computer.Window{}
		}
	}
	return false
}

// openWindows notes the windows before a program starts, to know the new one.
func (r *v2Run) openWindows() map[string]bool {
	lister, ok := r.v.backend.(computer.WindowLister)
	if !ok {
		return nil
	}
	list, err := lister.ListWindows(r.ctx)
	if err != nil {
		return nil
	}
	known := make(map[string]bool, len(list))
	for _, w := range list {
		known[w.WindowID] = true
	}
	return known
}

// newWindow returns the first window that was not there before and fits.
func (r *v2Run) newWindow(ctx context.Context, known map[string]bool, fits func(computer.Window) bool) (computer.Window, bool) {
	lister, ok := r.v.backend.(computer.WindowLister)
	if !ok || known == nil {
		return computer.Window{}, false
	}
	list, err := lister.ListWindows(ctx)
	if err != nil {
		return computer.Window{}, false
	}
	for _, w := range list {
		if !known[w.WindowID] && fits(w) {
			return w, true
		}
	}
	return computer.Window{}, false
}

// openSystem is for the programs of Windows itself, like cmd or Task Manager.
func (r *v2Run) openSystem(ctl computer.ScopedApps, app string) (string, error) {
	system, ok := ctl.(computer.SystemApps)
	if !ok {
		return "", computer.ErrAppNotFound
	}
	return system.OpenSystem(r.ctx, app, r.v.scopes.Allows)
}

func refusalOf(err error) (reason, process string, ok bool) {
	var refused *computer.WindowRefusedError
	if !errors.As(err, &refused) {
		return "", "", false
	}
	return refused.Reason, refused.Process, true
}
