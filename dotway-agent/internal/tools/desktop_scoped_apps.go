package tools

import (
	"context"
	"errors"
	"strings"
	"time"

	"dotway.dev/agent/internal/computer"
)

// activateNotFoundHint is returned when activate by app name finds no open
// window: a running process can have no visible top-level window (closed to
// the tray, still starting), so the exact window_id is the reliable selector.
const activateNotFoundHint = "no open top-level window matched this app name; run list_windows and activate the exact window_id, or use open to launch the app"

func (r *v2Run) dispatchScopedApp(i int, kind string, target computer.AppTarget, a map[string]any, started time.Time) bool {
	ctl, ok := r.v.backend.(computer.ScopedApps)
	if !ok {
		r.stop(i, phaseBlocked, "blocked", "UNAVAILABLE", computer.ErrUnavailable, started)
		return false
	}
	w, err := ctl.ActivateScoped(r.ctx, target, func(w computer.Window) error {
		return r.v.checkScope(r.ctx, w)
	})
	if err == nil {
		r.v.invalidateFrame()
		r.adopt(w)
		r.markEffect(i)
		if kind == "open" {
			r.receipt(i)["activated_existing"] = true
		}
		return true
	}
	if errors.Is(err, computer.ErrAppNotFound) && kind != "open" {
		if over, done := r.openPackaged(i, target.App, a, false, started); over {
			return done
		}
	}
	// "open" means one more window of a program that is used in several, also
	// when the one that is there runs as administrator and Dotway does not.
	reason, _, _ := refusalOf(err)
	outOfReach := reason == computer.RefusedAdministrator || reason == computer.RefusedSystem
	another := kind == "open" && (errors.Is(err, computer.ErrAppAmbiguous) || outOfReach) && r.v.controlsShell() && computer.SeveralWindows(target.App)
	if !errors.Is(err, computer.ErrAppNotFound) && !another || kind != "open" {
		r.stopScopedApp(i, err, started)
		return false
	}
	known := r.openWindows()
	id, err := ctl.OpenScoped(r.ctx, target.App, r.v.scopes.Allows)
	if errors.Is(err, computer.ErrAppNotFound) {
		if over, done := r.openPackaged(i, target.App, a, true, started); over {
			return done
		}
		id, err = r.openSystem(ctl, target.App)
	}
	if err != nil {
		r.stop(i, phaseBlocked, "blocked", desktopScopeCode(err, "APP_NOT_FOUND"), err, started)
		return false
	}
	r.v.invalidateFrame()
	r.markEffect(i)
	title, _ := a["expect_title"].(string)
	console := computer.ConsoleProgram(target.App)
	directMatch := func(w computer.Window) bool {
		return (w.ScopeID == id || console && computer.ConsoleHost(w.ProcessName)) && !w.ShellSurface && !known[w.WindowID] &&
			r.v.checkScope(r.ctx, w) == nil && strings.Contains(strings.ToLower(w.Title), strings.ToLower(title))
	}
	activatedMatch := func(w computer.Window) bool {
		return r.v.checkScope(r.ctx, w) == nil &&
			strings.Contains(strings.ToLower(w.Title), strings.ToLower(title))
	}
	activationTarget := computer.AppTarget{ScopeID: id}
	if target.App != "" {
		// Re-resolve the same installed application registration when the
		// launcher wrapper and GUI runtime have distinct executable identities.
		activationTarget = computer.AppTarget{App: target.App}
	}
	appeared := func(ctx context.Context) (computer.AppTarget, bool) {
		w, ok := r.newWindow(ctx, known, directMatch)
		return computer.AppTarget{WindowID: w.WindowID}, ok
	}
	if err = waitLaunchedScopedWindow(r.ctx, r.v.backend, ctl, activationTarget, appeared, directMatch, activatedMatch, r.adopt, r.v.checkScope); err != nil {
		r.stop(i, phaseUnknown, "outcome_unknown", ctxCode(err), errors.New("application launched but its expected window did not appear"), started)
		return false
	}
	return true
}

// stopScopedApp reports why no window came to the front.
func (r *v2Run) stopScopedApp(i int, err error, started time.Time) {
	switch {
	case errors.Is(err, computer.ErrActivationEffect):
		// Only this wrapped error proves an activation effect was dispatched
		// before verification failed.
		r.markEffect(i)
		r.stop(i, phaseUnknown, "outcome_unknown", "ACTIVATION_UNVERIFIED", err, started)
	case errors.Is(err, computer.ErrActivationDenied):
		r.stop(i, phaseBlocked, "blocked", "ACTIVATION_DENIED", err, started)
	case errors.Is(err, computer.ErrAppNotFound):
		r.stop(i, phaseBlocked, "blocked", "APP_NOT_FOUND", err, started)
		r.receipt(i)["hint"] = activateNotFoundHint
	case errors.Is(err, computer.ErrAppAmbiguous), errors.Is(err, computer.ErrAppUnverifiable),
		errors.Is(err, computer.ErrScopeDenied), errors.Is(err, computer.ErrUncontrollableWindow),
		errors.Is(err, computer.ErrUnavailable):
		// These are resolver/authorization/preflight failures. No OS effect
		// has been sent, so reporting outcome_unknown would overstate risk.
		r.stop(i, phaseBlocked, "blocked", desktopScopeCode(err, ctxCode(err)), err, started)
	default:
		code := desktopScopeCode(err, ctxCode(err))
		r.stop(i, phaseUnknown, "outcome_unknown", code, err, started)
	}
}

// openPackaged is the last way for a name: Notepad, Paint and Calculator have
// no executable to start. over is false if there is no such app,
// or none open for activate; then nothing was sent.
func (r *v2Run) openPackaged(i int, app string, a map[string]any, launch bool, started time.Time) (over, done bool) {
	ctl, ok := r.v.backend.(computer.PackagedApps)
	if !ok || app == "" {
		return false, false
	}
	w, launched, err := ctl.OpenPackaged(r.ctx, app, launch, func(w computer.Window) error {
		return r.v.checkScope(r.ctx, w)
	})
	title, _ := a["expect_title"].(string)
	switch {
	case !launched && errors.Is(err, computer.ErrAppNotFound):
		return false, false
	case !launched && err != nil:
		r.stopScopedApp(i, err, started)
		return true, false
	}
	r.v.invalidateFrame()
	r.markEffect(i)
	if err != nil || !strings.Contains(strings.ToLower(w.Title), strings.ToLower(title)) {
		r.stop(i, phaseUnknown, "outcome_unknown", ctxCode(err), errors.New("application launched but its expected window did not appear"), started)
		return true, false
	}
	r.adopt(w)
	if launch && !launched {
		r.receipt(i)["activated_existing"] = true
	}
	return true, true
}

// launchActivateEvery spaces foreground requests for a window the launched
// process has created but the OS did not bring to the front.
const launchActivateEvery = 400 * time.Millisecond

// waitLaunchedScopedWindow waits for the launched application's window. Windows
// refuses to let a newly started process take the foreground while another
// window holds it, so the window appears behind; after a short grace period the
// exact launched identity is activated through the same scope-checked path as
// an "activate" action.
func waitLaunchedScopedWindow(ctx context.Context, backend computer.Backend, ctl computer.ScopedApps, activationTarget computer.AppTarget,
	appeared func(context.Context) (computer.AppTarget, bool), directMatch, activatedMatch func(computer.Window) bool, found func(computer.Window),
	authorize func(context.Context, computer.Window) error) error {
	start := time.Now()
	lastActivate := time.Time{}
	for {
		// The cheap foreground shortcut accepts only the exact identity returned
		// by OpenScoped. Launcher/runtime aliases must go through ActivateScoped,
		// which re-resolves and authorizes the installed registration.
		if w, err := backend.ActiveWindow(ctx); err == nil && directMatch(w) {
			found(w)
			return nil
		}
		if time.Since(start) >= launchActivateEvery && time.Since(lastActivate) >= launchActivateEvery {
			lastActivate = time.Now()
			target := activationTarget
			if appeared != nil {
				if fresh, ok := appeared(ctx); ok {
					target = fresh
				}
			}
			w, err := ctl.ActivateScoped(ctx, target, func(w computer.Window) error {
				return authorize(ctx, w)
			})
			if err == nil && activatedMatch(w) {
				found(w)
				return nil
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
		}
		if err := sleepCtx(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
}
