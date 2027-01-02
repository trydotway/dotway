package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"strings"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/policy"
)

type v2Run struct {
	v        *visionRuntime
	ctx      context.Context
	opts     v2Options
	actions  []map[string]any
	receipts []map[string]any

	scope         string
	generation    uint64
	scopeWin      computer.Window
	haveWin       bool
	baseline      settleSample
	delta         image.Rectangle
	deltaWindowID string
	deltaBounds   computer.Bounds
	verifyRegion  *regionVerification

	inputDispatched  bool
	effectDispatched bool
	frame            *desktopFrame
	frameAfterInput  bool
	// startEpoch is the input epoch when the batch began; settleDeferred is
	// true while consecutive key/type actions share one settle (FR-082).
	startEpoch          uint64
	computerUseRevision int64
	settleDeferred      bool
	// cur is the action being processed; focusRecoveries counts safe
	// re-activations of the batch window before dispatch (FR-099).
	cur             int
	focusRecoveries int
	// typed is true once text was dispatched in this batch; unchangedFrames
	// counts settles whose frame still equals the batch-start frame after
	// typing (T1324: a stale capture must not read as "nothing happened").
	typed           bool
	unchangedFrames int
	// shortDrags counts drags below minDragDistance; unchangedDrags counts
	// drags whose settled frame still equals the frame before the drag.
	shortDrags     int
	unchangedDrags int
	field          fieldWatch
	front          computer.Window // of the person, while the batch works in another one
	tookFront      bool
	named          computer.Control // the target of a click by text, until the click has settled
	controls       string           // the last list of controls of this batch
	controlsOld    bool             // something was sent since
	controlsCode   string           // why a picture came without its list

	stopStatus string
	stopCode   string
	stopCause  error
	failed     int
}

// desktopUseV2 runs contract-v2 batches: scope check → dispatch → settle →
// optional verify → report, with truthful per-action phases.
func (v *visionRuntime) desktopUseV2(ctx context.Context, args map[string]any) (any, error) {
	opts, actions, err := parseDesktopUseV2(v, args)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, desktopV2ScopeKey{}, true), opts.timeout)
	defer cancel()
	r := &v2Run{v: v, ctx: ctx, opts: opts, actions: actions, computerUseRevision: v.computerUseRevision(), field: v.newFieldWatch()}
	if opts.expectedScope != "" || opts.expectedWindow != nil {
		// Pin observed pixels to the same application/window family as input,
		// even when the owner granted Computer Use to the whole device.
		r.ctx = context.WithValue(ctx, desktopCaptureFilterKey{}, r.inScope)
	}
	if v.scoped(ctx) {
		r.generation = v.scopes.Generation()
	}
	if err := v.backend.CheckCaptureSession(ctx); err != nil {
		if v.scoped(ctx) && errors.Is(err, computer.ErrUncontrollableWindow) {
			r.stop(0, phaseBlocked, "blocked", "UNCONTROLLABLE_WINDOW", err, time.Now())
			return r.response(), nil
		}
		return nil, err
	}
	r.execute()
	return r.response(), nil
}

func (r *v2Run) inScope(w computer.Window) bool {
	if !r.haveWin || r.v.checkScope(r.ctx, w) != nil {
		return false
	}
	if r.scope != "" {
		// An owned save dialog shares its root. Another independent
		// top-level window of the same executable does not.
		if r.v.scoped(r.ctx) && r.scopeWin.RootOwnerID != "" && w.RootOwnerID != "" && w.RootOwnerID != r.scopeWin.RootOwnerID {
			return false
		}
		return w.ScopeID == r.scope
	}
	if r.scopeWin.WindowID != "" {
		return w.WindowID == r.scopeWin.WindowID
	}
	return w.Title == r.scopeWin.Title && w.Bounds == r.scopeWin.Bounds
}

func (r *v2Run) adopt(w computer.Window) {
	r.scopeWin, r.haveWin = w, true
	if w.ScopeID != "" {
		r.scope = w.ScopeID
	}
}

func (r *v2Run) actor() desktopActor {
	actor, _ := desktopScope(r.ctx)
	return actor
}

func (r *v2Run) receipt(i int) map[string]any {
	for len(r.receipts) <= i {
		r.receipts = append(r.receipts, map[string]any{"index": len(r.receipts) + 1, "type": r.actions[len(r.receipts)]["type"],
			"input_dispatched": false, "effect_dispatched": false})
	}
	return r.receipts[i]
}

// stop records the phase of action i and marks the rest skipped.
func (r *v2Run) stop(i int, phase, status, code string, cause error, started time.Time) {
	rec := r.receipt(i)
	rec["phase"], rec["code"] = phase, code
	r.noteReceiptScope(rec)
	rec["input_dispatched"] = phase != phaseBlocked && rec["input_dispatched"] == true
	rec["effect_dispatched"] = phase != phaseBlocked && (rec["effect_dispatched"] == true || rec["input_dispatched"] == true)
	r.effectDispatched = r.effectDispatched || rec["effect_dispatched"] == true
	r.finishReceipt(rec, started)
	if cause != nil {
		rec["message"] = cause.Error()
	}
	if reason, process, ok := refusalOf(cause); ok {
		rec["window_refused"] = map[string]any{"reason": reason, "process_name": process}
	}
	for j := i + 1; j < len(r.actions); j++ {
		skipped := r.receipt(j)
		skipped["phase"], skipped["finished_at"] = phaseSkipped, rec["finished_at"]
	}
	r.stopStatus, r.stopCode, r.stopCause, r.failed = status, code, cause, i+1
}

func ctxCode(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "CANCELED"
	case errors.Is(err, context.DeadlineExceeded):
		return "DEADLINE_EXCEEDED"
	default:
		return "NATIVE_ACTION_FAILED"
	}
}

// precheck verifies the foreground window is in scope before input and
// returns it. It never sends input.
func (r *v2Run) precheck() (computer.Window, error) {
	w, err := r.v.scopedForeground(r.ctx)
	if err != nil {
		return w, err
	}
	if err := validateDesktopWindow(w); err != nil {
		return w, err
	}
	if !r.inScope(w) {
		if w.ScopeID != "" && w.ScopeID == r.scope {
			return w, errDesktopFocusChanged
		}
		if recovered, ok := r.recoverFocus(w); ok {
			r.scopeWin = recovered
			return recovered, nil
		}
		return w, errDesktopFocusChanged
	}
	r.scopeWin = w
	return w, nil
}

// maxFocusRecoveries bounds re-activations per batch so two applications
// cannot ping-pong the foreground.
const maxFocusRecoveries = 2

// recoverFocus re-activates the batch's own window when another application
// took the foreground before an action was dispatched (FR-099). It only
// targets the exact window identity the batch already verified, re-checks
// scope through the activation path, and confirms the identity afterwards.
// It fails closed: no recovery for a window owned by the batch window (a
// modal hosted by another process must be answered, not bypassed), for an
// unknown batch window, or after the per-batch limit. No input is sent.
func (r *v2Run) recoverFocus(foreign computer.Window) (computer.Window, bool) {
	if !r.haveWin {
		return computer.Window{}, false
	}
	w, ok := r.reactivate(foreign, r.scopeWin.WindowID, r.scopeWin.RootOwnerID, r.scopeWin.ScopeID)
	if !ok || !r.inScope(w) {
		return computer.Window{}, false
	}
	return w, true
}

// expectedWindowID names the exact window a caller expects at batch start:
// expected_window.window_id, or the window of this actor's latest frame when
// the caller pinned its scope with expected_scope.
func (r *v2Run) expectedWindowID() string {
	if r.opts.expectedWindow != nil && r.opts.expectedWindow.WindowID != "" {
		return r.opts.expectedWindow.WindowID
	}
	if rec := r.v.space; rec != nil && r.opts.expectedScope != "" && rec.windowID != "" && rec.owner == r.actor() &&
		(r.v.scopes == nil || rec.generation == r.v.scopes.Generation()) {
		return rec.windowID
	}
	return ""
}

// reactivate brings the exact target window forward through the scope-checked
// activation path; see recoverFocus for the fail-closed rules.
func (r *v2Run) reactivate(foreign computer.Window, targetID, targetRoot, targetScope string) (computer.Window, bool) {
	if !r.v.scoped(r.ctx) || targetID == "" || r.focusRecoveries >= maxFocusRecoveries {
		return computer.Window{}, false
	}
	if foreign.WindowID == targetID {
		return computer.Window{}, false
	}
	if foreign.RootOwnerID != "" && (foreign.RootOwnerID == targetID || (targetRoot != "" && foreign.RootOwnerID == targetRoot)) {
		return computer.Window{}, false
	}
	ctl, ok := r.v.backend.(computer.ScopedApps)
	if !ok {
		return computer.Window{}, false
	}
	r.focusRecoveries++
	w, err := ctl.ActivateScoped(r.ctx, computer.AppTarget{WindowID: targetID}, func(w computer.Window) error {
		return r.v.checkScope(r.ctx, w)
	})
	if err != nil || w.WindowID != targetID || (targetScope != "" && w.ScopeID != targetScope) {
		return computer.Window{}, false
	}
	if now, err := r.v.backend.ActiveWindow(r.ctx); err != nil || now.WindowID != targetID {
		return computer.Window{}, false
	}
	// Activation is an OS effect even though no input reached the app.
	r.markEffect(r.cur)
	rec := r.receipt(r.cur)
	n, _ := rec["focus_recovered"].(int)
	rec["focus_recovered"] = n + 1
	rec["focus_was"] = scopeSafeWindow(foreign, false)
	r.v.invalidateFrame()
	return w, true
}

// Ask First may prevent AX from returning the active window itself. An
// explicit input can request that exact app after checking the Portal grant.
// No probe, screenshot or window enumeration may prompt. End the action
// without dispatch even if macOS answers immediately. Never replay input.
func (r *v2Run) requestAppConsent(i int, err error) {
	requester, ok := r.v.backend.(interface {
		RequestForegroundConsent(context.Context, func(computer.Window) bool) bool
	})
	if !ok || !errors.Is(err, computer.ErrAppNotAllowed) || !r.v.scoped(r.ctx) ||
		r.inputDispatched || r.effectDispatched || r.ctx.Err() != nil {
		return
	}
	a := r.actions[i]
	switch a["type"] {
	case "click":
		mods, err := parseClickModifiers(a)
		if err != nil || mods&computer.ModMeta != 0 {
			return
		}
	case "move", "scroll", "type", "drag":
	case "key":
		chord, err := parseKeys(a["keys"].(string))
		shortcuts, _ := a["platform_shortcuts"].(bool)
		if err != nil || followsSystem(chord.PlatformShortcut(shortcutPlatform, shortcuts)) {
			return
		}
	default:
		return
	}
	if r.opts.expectedWindow != nil && !r.haveWin {
		return
	}
	generation := r.v.scopes.Generation()
	if requester.RequestForegroundConsent(r.ctx, func(w computer.Window) bool {
		if current, _, _ := r.computerUseStateCurrent(); !current {
			return false
		}
		requested, _ := a["scope_id"].(string)
		return w.Controllable && validateDesktopWindow(w) == nil && r.v.checkScope(r.ctx, w) == nil &&
			(r.opts.expectedScope == "" || r.opts.expectedScope == w.ScopeID) &&
			(requested == "" || requested == w.ScopeID) &&
			(!r.haveWin || (r.scopeWin.PID == w.PID && r.scopeWin.ScopeID == w.ScopeID)) &&
			generation == r.v.scopes.Generation()
	}) {
		r.receipt(i)["consent_requested"] = true
	}
}

func (r *v2Run) begin() bool {
	started := time.Now()
	r.startEpoch = r.v.epoch
	if r.opts.expectedEpoch != nil && uint64(*r.opts.expectedEpoch) != r.v.epoch {
		r.stop(0, phaseBlocked, "blocked", "STALE_STATE", errors.New("local desktop state changed since the supplied epoch"), started)
		return false
	}
	w, err := r.v.scopedForeground(r.ctx)
	if err == nil {
		err = validateDesktopWindow(w)
	}
	first := r.actions[0]["type"]
	if err != nil {
		r.requestAppConsent(0, err)
		// An unpinned open is allowed to start from an otherwise valid desktop
		// with no controllable foreground window. The scoped launcher still
		// resolves one installed app identity and authorizes it before effect.
		// A genuinely unavailable capture/input session remains blocked.
		if first == "open" && r.opts.expectedScope == "" && r.opts.expectedWindow == nil &&
			!errors.Is(err, computer.ErrUnavailable) {
			return true
		}
		// A shortcut of Windows does not belong to the window in front, but
		// from one with more rights no key arrives. The taskbar is a way out.
		if first == "key" && r.leavesForShell(err) {
			return true
		}
		// list_windows sends no input; it is how a caller finds the window
		// to activate when the foreground belongs to another application.
		// Verified OS taskbar/desktop chrome and elevated programs can be left
		// via the separately authorized target; they never become an input
		// scope. A locked or asking Windows is ErrUnavailable.
		if (first == "activate" || first == "list_windows") && r.opts.expectedScope == "" && r.opts.expectedWindow == nil &&
			(!errors.Is(err, computer.ErrUncontrollableWindow) || w.ShellSurface || w.Elevated) && !errors.Is(err, computer.ErrUnavailable) {
			return true
		}
		r.stop(0, phaseBlocked, "blocked", desktopScopeCode(err, "FOCUS_CHANGED"), err, started)
		return false
	}
	// Two independent documents or consoles can have identical titles and
	// application scopes. A pinned sibling must never receive the batch.
	if expected := r.opts.expectedWindow; expected != nil && expected.WindowID != "" &&
		r.opts.expectedScope != "" && w.ScopeID == r.opts.expectedScope && w.WindowID != expected.WindowID && w.RootOwnerID != expected.WindowID {
		r.stop(0, phaseBlocked, "blocked", "FOCUS_CHANGED", errDesktopFocusChanged, started)
		return false
	}
	if (r.opts.expectedScope != "" && w.ScopeID != r.opts.expectedScope) ||
		(r.opts.expectedWindow != nil && r.opts.expectedWindow.WindowID != "" && w.WindowID != r.opts.expectedWindow.WindowID) {
		// FR-099: the caller pinned the window it expects; bring exactly that
		// window back if another application took the foreground.
		if recovered, ok := r.reactivate(w, r.expectedWindowID(), "", r.opts.expectedScope); ok {
			w = recovered
		}
	}
	if r.opts.expectedScope != "" && w.ScopeID != r.opts.expectedScope {
		r.stop(0, phaseBlocked, "blocked", "FOCUS_CHANGED", errDesktopFocusChanged, started)
		return false
	}
	if r.opts.expectedWindow != nil {
		// When the caller already supplies the same verified scope, a
		// different HWND in that application can be a dialog or popup.
		if r.opts.expectedScope == "" {
			if _, err := r.v.checkedDesktopWindow(r.ctx, r.opts.expectedWindow); err != nil {
				r.stop(0, phaseBlocked, "blocked", desktopScopeCode(err, "FOCUS_CHANGED"), err, started)
				return false
			}
		}
	}
	r.adopt(w)
	return true
}

func (r *v2Run) settleOpts(a map[string]any) settleOptions {
	o, _ := parseSettle(a["settle"], r.opts.settle)
	o.Interval = defaultSettle.Interval
	return o
}

func (r *v2Run) ensureBaseline(a map[string]any) {
	r.baseline, r.delta, r.deltaWindowID = settleSample{}, image.Rectangle{}, ""
	if opts := r.settleOpts(a); !r.haveWin || !opts.enabled() || opts.fixed() {
		return
	}
	if w, err := r.precheck(); err == nil {
		r.baseline, _ = r.v.sampleSettledWindow(r.ctx, w)
	}
}

func (r *v2Run) computerUseStateCurrent() (bool, string, error) {
	if r.v.computerUseBlocked() {
		return false, "COMPUTER_USE_DISABLED", computer.ErrComputerUseDisabled
	}
	current := r.v.computerUseRevision()
	if current != r.computerUseRevision {
		return false, "COMPUTER_USE_STATE_CHANGED", errors.New("Computer Use state changed during the desktop batch")
	}
	return true, "", nil
}

func (r *v2Run) execute() {
	if ok, code, err := r.computerUseStateCurrent(); !ok {
		r.stop(0, phaseBlocked, "stopped", code, err, time.Now())
		return
	}
	if r.actions[0]["type"] == "background" && !r.beginBackground() || !r.begin() {
		return
	}
	for i, a := range r.actions {
		started := time.Now()
		r.cur = i
		rec := r.receipt(i)
		r.noteReceiptScope(rec)
		if err := r.ctx.Err(); err != nil {
			r.stop(i, phaseBlocked, "blocked", ctxCode(err), err, started)
			return
		}
		if ok, code, err := r.computerUseStateCurrent(); !ok {
			r.stop(i, phaseBlocked, "stopped", code, err, started)
			return
		}
		kind := a["type"].(string)
		if requestedScope, _ := a["scope_id"].(string); kind != "activate" && requestedScope != "" && requestedScope != r.scope {
			r.stop(i, phaseBlocked, "blocked", "SCOPE_CHANGED", errors.New("action scope_id does not match the observed application scope"), started)
			return
		}
		r.verifyRegion = nil
		if v2Mutating[kind] {
			if !r.prepareRegionVerification(i, a, started) {
				return
			}
			deferSettle := r.canDeferSettle(i, kind, a)
			if !r.settleDeferred && !namedClick(a) {
				// A chain of deferred actions keeps the baseline taken
				// before its first action, so the final settle compares
				// against the state before the whole chain.
				r.ensureBaseline(a)
			}
			ok := r.dispatch(i, kind, a, started)
			if !ok {
				return
			}
			r.frameAfterInput, r.controlsOld = true, true
			if r.keysFollow(i, a) && r.namedFocus(r.named) {
				r.receipt(i)["keyboard_in_target"] = true
				deferSettle = true
			}
			r.named = computer.Control{}
			if !r.afterInputMode(i, a, started, deferSettle) {
				return
			}
			r.settleDeferred = deferSettle
			if !r.frontKept(i, started) {
				return
			}
		} else {
			r.settleDeferred = false
			if !r.passive(i, kind, a, started) {
				return
			}
		}
		r.finishReceipt(rec, started)
	}
}

func (r *v2Run) finishReceipt(rec map[string]any, started time.Time) {
	now := time.Now()
	rec["duration_ms"] = float64(now.Sub(started).Microseconds()) / 1000
	rec["state_epoch"] = r.v.epoch
	rec["finished_at"] = now.UTC().Format(time.RFC3339Nano)
}

func (r *v2Run) noteReceiptScope(rec map[string]any) {
	if r.scope != "" && r.haveWin && r.v.checkScope(r.ctx, r.scopeWin) == nil {
		rec["scope_id"] = r.scope
	}
}

func (r *v2Run) markEffect(i int) {
	rec := r.receipt(i)
	rec["phase"], rec["effect_dispatched"] = phaseDispatched, true
	r.noteReceiptScope(rec)
	r.effectDispatched = true
}

func (r *v2Run) markDispatched(i int) {
	r.markEffect(i)
	r.receipt(i)["input_dispatched"] = true
	r.inputDispatched = true
}

func (r *v2Run) blockedFromPrecheck(i int, err error, started time.Time, partial bool) bool {
	if !partial {
		r.requestAppConsent(i, err)
	}
	code := "FOCUS_CHANGED"
	if !errors.Is(err, errDesktopFocusChanged) {
		code = desktopScopeCode(err, ctxCode(err))
	}
	if partial {
		r.stop(i, phaseFocusMoved, "stopped", code, err, started)
	} else {
		r.stop(i, phaseBlocked, "blocked", code, err, started)
	}
	return false
}

// errStaleImageFrame tells the caller both ways forward: a fresh observe, or
// screen coordinates, which never depend on a frame.
var errStaleImageFrame = errors.New("image coordinates need a current observation of this window; add an observe action before this one or use space screen")

func (r *v2Run) resolvePoint(a map[string]any, p image.Point, started time.Time, i int) (image.Point, bool) {
	if space, _ := a["space"].(string); space == "image" {
		rec := r.v.space
		scoped := r.v.scoped(r.ctx)
		if rec == nil || rec.scope != r.scope || (rec.window != computer.Bounds{} && rec.window != r.scopeWin.Bounds) ||
			(scoped && (rec.generation != r.v.scopes.Generation() || rec.owner != r.actor() || rec.windowID != r.scopeWin.WindowID)) {
			r.stop(i, phaseBlocked, "blocked", "STALE_FRAME", errStaleImageFrame, started)
			return image.Point{}, false
		}
		if scoped && rec.space.StateEpoch != r.v.epoch {
			// FR-083: the frame was taken when this batch began or by an
			// observe inside this batch, and only this batch's own effects
			// advanced the epoch since; the same window with the same
			// geometry maps the coordinates identically.
			if rec.space.StateEpoch < r.startEpoch || !(r.inputDispatched || r.effectDispatched) || (rec.window == computer.Bounds{}) {
				r.stop(i, phaseBlocked, "blocked", "STALE_FRAME", errStaleImageFrame, started)
				return image.Point{}, false
			}
			r.receipt(i)["frame_carried"] = true
		}
		screen, ok := rec.space.toScreen(p)
		if !ok {
			r.stop(i, phaseBlocked, "blocked", "TARGET_OUTSIDE_WINDOW", errors.New("image coordinates are outside the observed frame"), started)
			return image.Point{}, false
		}
		r.receipt(i)["screen_point"] = []int{screen.X, screen.Y}
		return screen, true
	}
	return p, true
}

// dispatch sends the OS effect of one mutating action. It returns false when
// the batch stopped.
func (r *v2Run) dispatch(i int, kind string, a map[string]any, started time.Time) bool {
	v := r.v
	switch kind {
	case "activate", "open":
		return r.dispatchApp(i, kind, a, started)
	case "move_window":
		return r.dispatchMoveWindow(i, a, started)
	case "stroke":
		return r.dispatchStroke(i, a, started)
	case "invoke":
		ref, _ := semanticRef(a["element_ref"])
		return r.dispatchSemanticInvoke(i, ref, started)
	case "press":
		return r.dispatchPress(i, a, started)
	case "key":
		chord, _ := parseKeys(a["keys"].(string))
		shortcuts, _ := a["platform_shortcuts"].(bool)
		chord = chord.PlatformShortcut(shortcutPlatform, shortcuts)
		repeat, _ := v2Int(a, "repeat", 1, 1, 100)
		r.receipt(i)["keys"] = chord.String()
		system := v.scoped(r.ctx) && followsSystem(chord)
		if system && !v.controlsShell() {
			return r.blockedFromPrecheck(i, computer.ErrScopeDenied, started, false)
		}
		if fieldKeys(chord) && !r.fieldReady(i, started) {
			return false
		}
		for k := 0; k < repeat; k++ {
			w, err := r.precheck()
			if err != nil {
				return r.blockedFromPrecheck(i, err, started, k > 0)
			}
			v.invalidateInputFrame()
			if err := v.inputBackend().(computer.Keyer).Key(v.inputContext(r.ctx, w), chord); err != nil {
				if errors.Is(err, computer.ErrInputNotSent) {
					return r.blockedFromPrecheck(i, err, started, k > 0)
				}
				r.receipt(i)["input_dispatched"] = true
				r.inputDispatched = true
				r.stop(i, phaseUnknown, "outcome_unknown", ctxCode(err), err, started)
				return false
			}
			r.markDispatched(i)
			if system && !r.followSystemKey(i, w, started) {
				return false
			}
		}
		return true
	case "type":
		return r.dispatchType(i, a, started)
	case "click", "move", "scroll":
		var p image.Point
		var ok bool
		if namedClick(a) {
			if p, ok = r.clickNamed(i, a, started); !ok {
				return false
			}
		}
		w, err := r.precheck()
		if err != nil {
			return r.blockedFromPrecheck(i, err, started, false)
		}
		if !ok {
			p, _ = desktopPoint(a)
			if p, ok = r.resolvePoint(a, p, started, i); !ok {
				return false
			}
		}
		if !desktopPointWithinWindow(p, &w) {
			return r.blockedFromPrecheck(i, errOutsideScopedWindow, started, false)
		}
		if err := v.checkScopedPointer(r.ctx, w, p); err != nil {
			return r.blockedFromPrecheck(i, err, started, false)
		}
		input := v.inputContext(r.ctx, w)
		v.invalidateInputFrame()
		switch kind {
		case "click":
			button, _ := v2String(a, "button", "left")
			count, _ := v2Int(a, "count", 1, 1, 3)
			mods, _ := parseClickModifiers(a)
			if v.scoped(r.ctx) && mods&computer.ModMeta != 0 {
				return r.blockedFromPrecheck(i, computer.ErrScopeDenied, started, false)
			}
			if r.typed {
				r.field.before(r.ctx, p)
				if desktop, ok := v.backend.(computer.ScopeIdentityDesktop); ok {
					hit, err := desktop.WindowAt(r.ctx, p)
					r.field.taken = err == nil && covers(w, hit)
				}
			}
			if ctl, ok := v.inputBackend().(computer.ClickController); ok {
				err = ctl.ClickWithOptions(input, p, button, count, mods)
			} else {
				err = v.backend.Click(input, p, button, count == 2)
			}
		case "move":
			err = v.inputBackend().(computer.PointerController).Move(input, p)
		case "scroll":
			dx, _ := v2Int(a, "dx", 0, -120, 120)
			dy, _ := v2Int(a, "dy", 0, -120, 120)
			err = v.inputBackend().(computer.PointerController).Scroll(input, p, dx, dy)
		}
		if err != nil {
			if errors.Is(err, computer.ErrInputNotSent) {
				return r.blockedFromPrecheck(i, err, started, false)
			}
			r.markDispatched(i)
			r.stop(i, phaseUnknown, "outcome_unknown", desktopScopeCode(err, ctxCode(err)), err, started)
			return false
		}
		r.markDispatched(i)
		return true
	case "drag":
		w, err := r.precheck()
		if err != nil {
			return r.blockedFromPrecheck(i, err, started, false)
		}
		from, _ := parsePair(a["from"], "from")
		to, _ := parsePair(a["to"], "to")
		var ok bool
		if from, ok = r.resolvePoint(a, from, started, i); !ok {
			return false
		}
		if to, ok = r.resolvePoint(a, to, started, i); !ok {
			return false
		}
		if !desktopPointWithinWindow(from, &w) || !desktopPointWithinWindow(to, &w) {
			steps, _ := v2Int(a, "steps", 24, 2, 64)
			return r.dragOut(i, w, interpolateDrag(from, to, steps), started)
		}
		distance := int(math.Round(math.Hypot(float64(to.X-from.X), float64(to.Y-from.Y))))
		r.receipt(i)["drag_distance_px"] = distance
		if distance < minDragDistance {
			// Many applications ignore pointer moves below their drag
			// threshold. The drag is still sent; the caller is told why it
			// may have had no effect.
			r.receipt(i)["short_drag"] = true
			r.shortDrags++
		}
		steps, _ := v2Int(a, "steps", 12, 2, 64)
		points := interpolateDrag(from, to, steps)
		for _, p := range points {
			if err := v.checkScopedPointer(r.ctx, w, p); err != nil {
				return r.blockedFromPrecheck(i, err, started, false)
			}
		}
		hold, _ := v2Int(a, "hold_ms", 50, 0, 500)
		ctx := computer.WithDragHold(v.strokeContext(r.ctx, w), time.Duration(hold)*time.Millisecond)
		v.invalidateInputFrame()
		if err := v.inputBackend().(computer.Drawer).Draw(ctx, points); err != nil {
			if errors.Is(err, computer.ErrInputNotSent) {
				return r.blockedFromPrecheck(i, err, started, false)
			}
			r.receipt(i)["input_dispatched"] = true
			r.inputDispatched = true
			r.stop(i, phaseUnknown, "outcome_unknown", ctxCode(err), err, started)
			return false
		}
		r.markDispatched(i)
		return true
	}
	return true
}

// fieldReady stops keys that would go to the field of the previous text,
// because the click meant to leave it was taken by something else.
func (r *v2Run) fieldReady(i int, started time.Time) bool {
	err := r.field.ready(r.ctx)
	switch {
	case errors.Is(err, errFieldKept):
		r.stop(i, phaseBlocked, "blocked", "FIELD_UNCHANGED", fmt.Errorf("%w, so these keys were not sent; something like a list of suggestions may have covered the place; press tab to get to the next field, or look before going on", err), started)
	case err != nil:
		return r.blockedFromPrecheck(i, err, started, false)
	}
	return err == nil
}

type typeSegment struct {
	text string
	key  string
	mods computer.Modifier
}

func splitTypeSegments(text, newline, tab, commit string) []typeSegment {
	var out []typeSegment
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, typeSegment{text: cur.String()})
			cur.Reset()
		}
	}
	for _, ch := range text {
		switch {
		case ch == '\n' || ch == '\r':
			flush()
			if ch == '\r' {
				continue // "\r\n" produces one Enter
			}
			segment := typeSegment{key: "enter"}
			if newline == "literal" {
				// A line break that sends nothing. As a character most
				// programs drop it, so the text arrived in one line.
				segment.mods = computer.ModShift
			}
			out = append(out, segment)
		case ch == '\t' && tab == "key":
			flush()
			out = append(out, typeSegment{key: "tab"})
		default:
			cur.WriteRune(ch)
		}
	}
	flush()
	if commit == "enter" || commit == "tab" {
		out = append(out, typeSegment{key: commit})
	}
	return out
}

func (r *v2Run) dispatchType(i int, a map[string]any, started time.Time) bool {
	v := r.v
	newline, _ := v2String(a, "newline", "enter")
	tab, _ := v2String(a, "tab", "key")
	commit, _ := v2String(a, "commit", "none")
	segments := splitTypeSegments(a["text"].(string), newline, tab, commit)
	if a["text"].(string) != "" {
		r.typed = true
	}
	if !r.fieldReady(i, started) {
		return false
	}
	keyer, hasKeys := v.inputBackend().(computer.Keyer)
	sent := 0
	for _, seg := range segments {
		w, err := r.precheck()
		if err != nil {
			return r.blockedFromPrecheck(i, err, started, sent > 0)
		}
		ctx := v.inputContext(r.ctx, w)
		v.invalidateInputFrame()
		switch {
		case seg.key != "" && hasKeys:
			err = keyer.Key(ctx, computer.KeyChord{Key: seg.key, Mods: seg.mods})
		case seg.key == "enter":
			err = v.inputBackend().Type(ctx, "\n", 0)
		case seg.key == "tab":
			err = v.inputBackend().Type(ctx, "\t", 0)
		default:
			err = v.inputBackend().Type(ctx, seg.text, 0)
		}
		if err != nil {
			if errors.Is(err, computer.ErrInputNotSent) {
				return r.blockedFromPrecheck(i, err, started, sent > 0)
			}
			r.receipt(i)["input_dispatched"] = true
			r.inputDispatched = true
			r.stop(i, phaseUnknown, "outcome_unknown", ctxCode(err), err, started)
			return false
		}
		sent++
		r.markDispatched(i)
	}
	r.receipt(i)["segments"] = sent
	if sent > 0 && windowsConsole(r.scopeWin.ProcessName) {
		r.receipt(i)["text_delivery"] = "unverified"
	}
	return true
}

// windowsConsole names hosts where Windows can dispatch Unicode input without
// the console accepting it. A settled frame, even a blinking caret, is not a
// readback, so no typing tool may report such text as entered.
func windowsConsole(process string) bool {
	switch strings.ToLower(process) {
	case "powershell.exe", "pwsh.exe", "cmd.exe", "conhost.exe", "windowsterminal.exe":
		return true
	}
	return false
}

func (r *v2Run) dispatchApp(i int, kind string, a map[string]any, started time.Time) bool {
	v := r.v
	app, _ := a["app"].(string)
	id, _ := a["window_id"].(string)
	scope, _ := a["scope_id"].(string)
	target := computer.AppTarget{App: app, WindowID: id, ScopeID: scope}
	if v.scoped(r.ctx) {
		return r.dispatchScopedApp(i, kind, target, a, started)
	}
	ctl, hasCtl := v.backend.(computer.AppController)
	if hasCtl {
		v.invalidateFrame()
		w, err := ctl.Activate(r.ctx, target)
		switch {
		case err == nil:
			r.adopt(w)
			rec := r.receipt(i)
			r.markEffect(i)
			if kind == "open" {
				rec["activated_existing"] = true
			}
			return true
		case errors.Is(err, computer.ErrActivationEffect):
			r.markEffect(i)
			r.stop(i, phaseUnknown, "outcome_unknown", "ACTIVATION_UNVERIFIED", err, started)
			return false
		case errors.Is(err, computer.ErrActivationDenied):
			r.stop(i, phaseBlocked, "blocked", "ACTIVATION_DENIED", err, started)
			return false
		case errors.Is(err, computer.ErrAppNotFound) && kind == "open":
			// No window yet: launch below.
		case errors.Is(err, computer.ErrAppNotFound):
			r.stop(i, phaseBlocked, "blocked", "APP_NOT_FOUND", err, started)
			r.receipt(i)["hint"] = activateNotFoundHint
			return false
		default:
			r.stop(i, phaseUnknown, "outcome_unknown", ctxCode(err), err, started)
			return false
		}
	}
	// open: launch from OS registrations, then wait for its window. Desktop
	// metadata resolvers (macOS bundles, XDG entries) bind one identity; an
	// ambiguous or unverifiable entry stops without the legacy PATH fallback.
	var launchErr error
	identity := ""
	switch launcher, isLauncher := v.backend.(computer.AppLauncher); {
	case hasCtl:
		launchErr = ctl.OpenApp(r.ctx, app)
	case isLauncher:
		identity, launchErr = launcher.LaunchApp(r.ctx, app)
	default:
		launchErr = computer.ErrAppNotFound
	}
	if errors.Is(launchErr, computer.ErrAppNotFound) {
		identity, launchErr = "", openDesktopApp(app)
	}
	if launchErr != nil {
		r.stop(i, phaseBlocked, "blocked", desktopScopeCode(launchErr, "APP_NOT_FOUND"), launchErr, started)
		return false
	}
	v.invalidateFrame()
	r.markEffect(i)
	title, _ := a["expect_title"].(string)
	if title == "" {
		title = strings.TrimSuffix(app, ".exe")
	}
	if identity != "" {
		r.receipt(i)["app_identity"] = identity
	}
	w, err := waitLaunchedWindow(r.ctx, v.backend, title, identity)
	if err != nil {
		r.stop(i, phaseUnknown, "outcome_unknown", ctxCode(err), errors.New("application launched but its window did not appear"), started)
		return false
	}
	r.adopt(w)
	r.receipt(i)["phase"] = phaseDispatched
	return true
}

// canDeferSettle reports whether action i may skip its own settle because the
// next action is more keyboard input into the same top-level window (FR-082).
// Dialogs and popups (whose root owner is another window), modifier chords,
// function keys and Escape always settle: they are the inputs that open or
// close windows. An explicit settle or verify on the action is honoured.
func (r *v2Run) canDeferSettle(i int, kind string, a map[string]any) bool {
	if kind != "key" && kind != "type" {
		return false
	}
	if _, ok := a["settle"]; ok {
		return false
	}
	if _, ok := a["verify"]; ok {
		return false
	}
	if i+1 >= len(r.actions) {
		return false
	}
	if namedClick(r.actions[i+1]) {
		// The next click waits for its own target, but Enter may replace the
		// screen, and the old one can have a control with the same text.
		if commit, _ := a["commit"].(string); kind != "type" || commit == "enter" || strings.ContainsAny(a["text"].(string), "\r\n") {
			return false
		}
	} else if next, _ := r.actions[i+1]["type"].(string); next != "key" && next != "type" {
		return false
	}
	w := r.scopeWin
	if !r.haveWin || w.WindowID == "" || w.RootOwnerID != w.WindowID {
		return false
	}
	if kind == "key" {
		raw, _ := a["keys"].(string)
		chord, err := parseKeys(raw)
		if err != nil || chord.Mods&^computer.ModShift != 0 {
			return false
		}
		switch k := chord.Key; {
		case k == "escape" || k == "esc" || k == "apps" || k == "menu" || k == "alt":
			return false
		case len(k) >= 2 && k[0] == 'f' && k[1] >= '1' && k[1] <= '9':
			return false
		}
	}
	return true
}

// keysFollow reports whether action i only chooses the field for the next one.
func (r *v2Run) keysFollow(i int, a map[string]any) bool {
	if i+1 >= len(r.actions) || !namedClick(a) || a["settle"] != nil || a["verify"] != nil {
		return false
	}
	next, _ := r.actions[i+1]["type"].(string)
	return next == "key" || next == "type"
}

// afterInput settles, detects focus moves, and runs the action's verify.
func (r *v2Run) afterInput(i int, a map[string]any, started time.Time) bool {
	return r.afterInputMode(i, a, started, false)
}

// afterInputMode is afterInput; deferred skips the settle wait (the focus
// check still runs) and records settle_deferred on the receipt.
func (r *v2Run) afterInputMode(i int, a map[string]any, started time.Time, deferred bool) bool {
	rec := r.receipt(i)
	opts := r.settleOpts(a)
	if a["settle"] == nil && r.opts.settle == defaultSettle && i+1 < len(r.actions) && waitsForText(r.actions[i+1]) {
		opts.Reacted = opts.Interval
	}
	if deferred {
		rec["settle_deferred"] = true
	}
	if opts.fixed() && r.haveWin && !deferred {
		if err := sleepCtx(r.ctx, opts.Min); err != nil {
			r.stop(i, phaseUnknown, "outcome_unknown", ctxCode(err), err, started)
			return false
		}
		rec["waited_ms"] = opts.Min.Milliseconds()
	}
	if opts.enabled() && !opts.fixed() && r.haveWin && !deferred {
		res, err := r.v.settle(r.ctx, r.inScope, r.baseline, opts)
		if err != nil {
			r.stop(i, phaseUnknown, "outcome_unknown", ctxCode(err), err, started)
			return false
		}
		rec["settle"] = res.toMap()
		if res.FocusMoved {
			if r.followShell(i, res.Window) {
				return true
			}
			r.focusMoved(i, res.Window, started)
			return false
		}
		rec["phase"] = phaseSettled
		if kind, _ := a["type"].(string); kind == "drag" && !res.Changed && r.baseline.comparable(res.sample) {
			// A drag that changed nothing on screen is not proof of success.
			rec["frame_unchanged_after_input"] = true
			r.unchangedDrags++
		} else if r.typed && !res.Changed && r.baseline.comparable(res.sample) {
			// Frame stability alone cannot establish whether text was accepted.
			rec["frame_unchanged_after_input"] = true
			r.unchangedFrames++
		}
		if res.Settled && res.Window.WindowID != "" {
			r.delta, r.deltaWindowID, r.deltaBounds = res.ChangedRect, res.Window.WindowID, res.Window.Bounds
		}
		if !res.Settled {
			rec["code"] = "SETTLE_TIMEOUT"
		}
	} else {
		w, err := r.v.backend.ActiveWindow(r.ctx)
		if err == nil && r.haveWin && !r.inScope(w) {
			if r.followShell(i, w) {
				return true
			}
			r.focusMoved(i, w, started)
			return false
		}
		if err == nil && r.inScope(w) {
			r.scopeWin = w
		}
	}
	if expected, _ := a["expect_title"].(string); expected != "" {
		w, err := r.v.backend.ActiveWindow(r.ctx)
		if err != nil || !r.inScope(w) || !strings.Contains(strings.ToLower(w.Title), strings.ToLower(expected)) {
			if err == nil {
				rec["focus_after"] = scopeSafeWindow(w, false)
			}
			r.stop(i, phaseVerifyFail, "verify_failed", "VERIFY_FAILED",
				errors.New("opened application did not keep its expected window active"), started)
			return false
		}
		r.scopeWin = w
	}
	if c, ok := a["verify"]; ok {
		return r.verify(i, c, started)
	}
	return true
}

func (r *v2Run) focusMoved(i int, w computer.Window, started time.Time) {
	rec := r.receipt(i)
	rec["focus_after"] = scopeSafeWindow(w, false)
	r.stop(i, phaseFocusMoved, "stopped", "FOCUS_MOVED", errors.New("a desktop effect was dispatched and focus moved outside the application scope; observe before acting again"), started)
}

func (r *v2Run) verify(i int, raw any, started time.Time) bool {
	kind, value, _ := parseCondition(raw, false)
	w, err := r.v.backend.ActiveWindow(r.ctx)
	ok := false
	if err == nil && r.inScope(w) {
		switch kind {
		case "title_contains":
			ok = strings.Contains(strings.ToLower(w.Title), strings.ToLower(value.(string)))
		case "window_in_scope":
			ok = r.inScope(w)
		case "region_changed":
			ok = r.verifyChangedRegion(w, value.(image.Rectangle))
		case "image_hash_differs":
			ok = r.verifyChangedImage(w, value.(string))
		case "text_visible":
			if err := r.namedVisible(r.ctx, value.(string)); err != nil {
				code := "VERIFY_FAILED"
				if !errors.Is(err, errNameMissing) {
					code = desktopScopeCode(err, code)
				}
				r.stop(i, phaseVerifyFail, "verify_failed", code, err, started)
				return false
			}
			ok = true
		case "value_equals", "value_matches":
			condition := value.(semanticCondition)
			actual, err := r.v.readSemanticValue(r.ctx, condition.ref, &w, nil)
			if err != nil {
				r.stop(i, phaseVerifyFail, "verify_failed", desktopScopeCode(err, "VERIFY_FAILED"), err, started)
				return false
			}
			if condition.pattern == nil {
				ok = actual == condition.value
			} else {
				ok = condition.pattern.MatchString(actual)
			}
		case "file_exists":
			code := "FILE_SCOPE_DENIED"
			if manager, err := policy.Global(); err == nil {
				code = checkApprovedFile(manager, value.(fileCondition))
			}
			if code != "" {
				r.stop(i, phaseVerifyFail, "verify_failed", code, errors.New(fileVerifyMessage(code)), started)
				return false
			}
			ok = true
		}
	}
	if !ok {
		r.stop(i, phaseVerifyFail, "verify_failed", "VERIFY_FAILED", errors.New("verify condition "+kind+" was not met"), started)
		return false
	}
	if kind == "value_equals" || kind == "value_matches" {
		if rec := r.receipt(i); rec["text_delivery"] == "unverified" {
			rec["text_delivery"] = "value_condition_met"
		}
	}
	r.receipt(i)["phase"] = phaseVerified
	return true
}

// passive runs non-mutating actions.
func (r *v2Run) passive(i int, kind string, a map[string]any, started time.Time) bool {
	rec := r.receipt(i)
	switch kind {
	case "verify":
		return r.verify(i, a["condition"], started)
	case "list_windows":
		return r.listWindows(i, started)
	case "background":
		rec["phase"], rec["window"] = phaseCompleted, scopeSafeWindow(r.scopeWin, true)
		return true
	case "observe":
		spec, _ := parseObserve(a)
		// An unqualified checkpoint inherits the caller's explicit ROI.
		// Otherwise a bare observe silently widens the frame and changes
		// image-coordinate mapping. Explicit action settings and a final
		// mode none retain their existing contract.
		if len(a) == 1 && r.opts.observe.Mode == "region" {
			spec = r.opts.observe
		}
		var frame *desktopFrame
		var err error
		if needsControls(spec) {
			err = r.observeControls()
		} else {
			frame, _, err = r.observe(spec)
		}
		if err != nil {
			code := desktopScopeCode(err, "OBSERVATION_FAILED")
			if named, ok := namedCode(err); ok {
				code = named
			}
			if errors.Is(err, errDesktopFocusChanged) {
				code = "FOCUS_CHANGED"
			}
			r.stop(i, phaseBlocked, "blocked", code, err, started)
			return false
		}
		rec["phase"] = phaseCompleted
		if frame != nil {
			rec["hash"], rec["captured_at"] = frame.hash, frame.capturedAt.UTC().Format(time.RFC3339Nano)
			rec["observation_mode"] = frame.mode
			r.frame, r.frameAfterInput = frame, false
		}
		if spec.Controls {
			r.addControls()
		}
		return true
	case "wait_for":
		cond, value, _ := parseCondition(a["condition"], true)
		timeout, _ := v2Int(a, "timeout_ms", 5000, 100, 30_000)
		ctx, cancel := context.WithTimeout(r.ctx, time.Duration(timeout)*time.Millisecond)
		defer cancel()
		var err error
		switch cond {
		case "title_contains":
			title := strings.ToLower(value.(string))
			// From Run, the desktop or a folder the window of another program is
			// what a caller waits for.
			fromShell := computer.ShellWindow(r.scopeWin) && r.opts.expectedScope == "" && r.opts.expectedWindow == nil && !r.inBackground()
			err = pollWindow(ctx, r.v.backend, func(w computer.Window) bool {
				return (r.inScope(w) || fromShell && r.v.checkScope(ctx, w) == nil) && strings.Contains(strings.ToLower(w.Title), title)
			}, r.adopt)
		case "window_change", "window_in_scope":
			startID := r.scopeWin.WindowID
			err = pollWindow(ctx, r.v.backend, func(w computer.Window) bool {
				if cond == "window_change" {
					return w.WindowID != startID && r.inScope(w)
				}
				return r.inScope(w)
			}, func(w computer.Window) { r.adopt(w) })
		case "region_change":
			err = r.waitForRegionChange(ctx, value.(image.Rectangle))
		case "text_visible":
			patience := time.Duration(timeout) * time.Millisecond
			if err = waitNamed(r.ctx, patience, func(ctx context.Context) error { return r.namedVisible(ctx, value.(string)) }); errors.Is(err, errNameMissing) {
				err = context.DeadlineExceeded
			}
		case "text_in_region":
			err = r.v.waitForSemanticText(ctx, r.scopeWin, value.(semanticTextCondition))
		case "region_stable":
			var res settleResult
			opts := r.opts.settle
			opts.Timeout, opts.Interval = time.Duration(timeout)*time.Millisecond, defaultSettle.Interval
			res, err = r.v.settle(ctx, r.inScope, settleSample{}, opts)
			if err == nil && res.FocusMoved {
				r.focusMovedPassive(i, res.Window, started)
				return false
			}
			if err == nil && !res.Settled {
				err = context.DeadlineExceeded
			}
			rec["settle"] = res.toMap()
		}
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && r.ctx.Err() == nil &&
				(cond != "text_in_region" || ctx.Err() == context.DeadlineExceeded) {
				r.stop(i, phaseVerifyFail, "verify_failed", "WAIT_TIMEOUT", errors.New("wait_for "+cond+" timed out"), started)
			} else {
				code := ctxCode(err)
				if cond == "text_in_region" {
					code = desktopScopeCode(err, code)
					// Provider errors can contain native strings. Expose only the classified code.
					err = errors.New("scoped semantic text could not be verified")
				}
				r.stop(i, phaseBlocked, "blocked", code, err, started)
			}
			return false
		}
		rec["phase"] = phaseCompleted
		return true
	}
	return true
}

// maxListedWindows bounds the list_windows receipt.
const maxListedWindows = 64

// listWindows reports the top-level windows a caller may activate by
// window_id. Under an enforced scope only in-scope windows are described;
// others are counted, never named. It sends no input.
func (r *v2Run) listWindows(i int, started time.Time) bool {
	rec := r.receipt(i)
	lister, ok := r.v.backend.(computer.WindowLister)
	if !ok {
		r.stop(i, phaseBlocked, "blocked", "UNAVAILABLE", errors.New("this desktop cannot list windows; observe the foreground window instead"), started)
		return false
	}
	windows, err := lister.ListWindows(r.ctx)
	if err != nil {
		r.stop(i, phaseBlocked, "blocked", desktopScopeCode(err, ctxCode(err)), err, started)
		return false
	}
	active := r.v.frontWindow(r.ctx)
	listed, hidden := make([]map[string]any, 0, len(windows)), 0
	for _, w := range windows {
		if r.v.checkScope(r.ctx, w) != nil {
			hidden++
			continue
		}
		if len(listed) == maxListedWindows {
			rec["truncated"] = true
			break
		}
		entry := scopeSafeWindow(w, true)
		entry["foreground"] = w.WindowID != "" && w.WindowID == active.WindowID
		listed = append(listed, entry)
	}
	rec["windows"] = listed
	if hidden > 0 {
		rec["hidden_windows"] = hidden
	}
	rec["phase"] = phaseCompleted
	return true
}

func (r *v2Run) focusMovedPassive(i int, w computer.Window, started time.Time) {
	r.receipt(i)["focus_after"] = scopeSafeWindow(w, false)
	r.stop(i, phaseVerifyFail, "verify_failed", "FOCUS_CHANGED", errors.New("focus moved outside the application scope"), started)
}

func pollWindow(ctx context.Context, backend computer.Backend, match func(computer.Window) bool, found func(computer.Window)) error {
	for {
		w, err := backend.ActiveWindow(ctx)
		if err == nil && match(w) {
			found(w)
			return nil
		}
		if err := sleepCtx(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
}

// observe captures per spec when the foreground window is in scope.
func (r *v2Run) observe(spec observeSpec) (*desktopFrame, computer.Window, error) {
	return r.observeFrame(spec, true)
}

func (r *v2Run) observeFrame(spec observeSpec, remember bool) (*desktopFrame, computer.Window, error) {
	w, err := r.v.scopedForeground(r.ctx)
	if err != nil {
		return nil, w, err
	}
	if r.haveWin && !r.inScope(w) {
		return nil, w, errDesktopFocusChanged
	}
	if !r.haveWin {
		r.adopt(w)
	}
	if spec.Mode == "none" {
		return nil, w, nil
	}
	var rect image.Rectangle
	mode := spec.Mode
	switch spec.Mode {
	case "delta":
		rect = r.v.desktopCaptureRect(r.ctx, w)
		if r.deltaWindowID == w.WindowID && r.deltaBounds == w.Bounds && r.delta.In(rect) && !r.delta.Empty() && r.delta != rect {
			rect = r.delta
		} else {
			mode = "window"
		}
	case "window", "thumb":
		rect = r.v.desktopCaptureRect(r.ctx, w)
	case "full":
		rect = r.v.virtualDesktopRect(r.ctx)
	case "region":
		if rect, err = r.partRect(spec, w); err != nil {
			return nil, w, err
		}
	}
	if rect.Empty() {
		return nil, w, errors.New("nothing to capture")
	}
	capturedAt := time.Now()
	var report computer.CaptureReport
	captureCtx := computer.WithCaptureReport(r.ctx, &report)
	if mode == "full" {
		captureCtx = withFullDisplayCapture(captureCtx)
	} else if mode == "window" || mode == "thumb" || mode == "delta" {
		captureCtx = computer.WithCaptureWindow(captureCtx, w)
	}
	img, err := r.v.capturePixels(captureCtx, &rect, true)
	if err != nil {
		return nil, w, err
	}
	health := newPixelHealth(report, img)
	regionHash := ""
	if remember && mode == "region" && rect.In(r.v.desktopCaptureRect(r.ctx, w)) {
		regionHash = fingerprintRegion(img)
	}
	b := img.Bounds()
	dw, dh := targetSize(b.Dx(), b.Dy(), spec.MaxEdge)
	if dw != b.Dx() || dh != b.Dy() {
		img = resizeArea(img, dw, dh)
	}
	fingerprint := fingerprintDesktopImage(img)
	quality := 80
	if spec.Format == "webp" {
		quality = 75
	}
	selection, err := resolveDesktopCodec(img, spec.Format, quality, spec.Auto)
	if err != nil {
		return nil, w, err
	}
	raw, mime, err := encodeDesktopImageResolved(r.ctx, img, selection, nil)
	if err != nil {
		return nil, w, err
	}
	if after, err := r.v.backend.ActiveWindow(r.ctx); err != nil || !r.inScope(after) ||
		((!remember || regionHash != "" || mode == "delta" || mode == "window" || mode == "thumb") &&
			(after.WindowID != w.WindowID || after.Bounds != w.Bounds)) {
		return nil, w, errDesktopFocusChanged
	}
	payload := base64.StdEncoding.EncodeToString(raw)
	frame := &desktopFrame{data: payload, mode: mode, hash: fingerprint, capturedAt: capturedAt, epoch: r.v.epoch,
		width: dw, height: dh, bytes: len(raw), mime: mime, profile: selection.profileKey(), codec: selection,
		space: newCoordinateSpace(rect, dw, dh, r.v.epoch), health: health}
	if remember {
		rec := &spaceRecord{space: frame.space, scope: r.scope, owner: r.actor(), windowID: w.WindowID,
			generation: r.generation, hash: frame.hash, regionHash: regionHash, observe: spec}
		if mode == "window" || mode == "thumb" || mode == "delta" || regionHash != "" {
			rec.window = w.Bounds
		}
		r.v.space = rec
	}
	return frame, w, nil
}

func scopeSafeWindow(w computer.Window, inScope bool) map[string]any {
	out := map[string]any{"x": w.X, "y": w.Y, "width": w.Width, "height": w.Height, "in_scope": inScope}
	if inScope {
		if w.ProcessName != "" {
			out["process_name"] = w.ProcessName
		}
		if w.PID != 0 {
			out["pid"] = w.PID
		}
		if w.RootOwnerID != "" {
			out["root_owner_id"] = w.RootOwnerID
		}
		out["title"], out["window_id"] = w.Title, w.WindowID
		if w.ScopeID != "" {
			out["scope_id"] = w.ScopeID
		}
	}
	return out
}

func (r *v2Run) response() map[string]any {
	status := r.stopStatus
	if status == "" {
		status = "ready"
	}
	completed, verified := 0, 0
	for _, rec := range r.receipts {
		if rec["phase"] == phaseVerified {
			verified++
		}
		switch rec["phase"] {
		case phaseSkipped, phaseBlocked, nil:
		default:
			completed++
		}
	}
	state := map[string]any{
		"status": status, "contract": 2, "completed": completed, "verified": verified, "receipts": r.receipts,
		"input_dispatched": r.inputDispatched, "effect_dispatched": r.effectDispatched,
		"retryable":   status == "blocked" && !r.effectDispatched,
		"state_epoch": r.v.epoch,
	}
	if r.stopCode != "" {
		state["code"], state["failed_action"] = r.stopCode, r.failed
	}
	if r.inBackground() {
		state["background"] = r.backgroundState()
	}
	state["summary"] = r.summary(status, completed)
	isError := status == "blocked" || status == "verify_failed" || status == "outcome_unknown"
	// Final observation, only inside the scope and never after an error stop.
	var finalWin computer.Window
	haveFinal := false
	if w, err := r.v.backend.ActiveWindow(r.ctx); err == nil {
		finalWin, haveFinal = w, true
	}
	if haveFinal {
		in := r.inScope(finalWin)
		window := finalWin
		if !in {
			window = computer.Window{Bounds: finalWin.Bounds}
		}
		state["window"] = window
		state["window_scope"] = scopeSafeWindow(finalWin, in)
		if in && !isError && status != "stopped" && needsControls(r.opts.observe) {
			if r.controls == "" || r.controlsOld {
				if err := r.observeControls(); err != nil {
					state["observation_error"] = desktopScopeCode(err, "OBSERVATION_FAILED")
				}
			}
			// A picture that a step of this batch asked for goes out with the list.
		} else if in && !isError && status != "stopped" && r.opts.observe.Mode != "none" && (r.frame == nil || r.frameAfterInput) {
			frame, err := r.finalObservation()
			if err == nil && frame != nil {
				r.frame, r.frameAfterInput = frame, false
			} else if err != nil {
				state["observation_error"] = desktopScopeCode(err, "OBSERVATION_FAILED")
				// A failed closing capture cannot turn a dispatched action
				// into an invitation to replay it. Keep the original receipts.
				if errors.Is(err, computer.ErrCaptureInvalid) {
					status = "blocked"
					if r.effectDispatched {
						status = "outcome_unknown"
					}
					r.stopCode, r.stopCause = "CAPTURE_INVALID", err
					state["status"], state["code"], state["summary"] = status, r.stopCode, r.summary(status, completed)
					state["retryable"] = !r.effectDispatched
					isError = true
				}
			}
		}
	}
	if haveFinal && r.inScope(finalWin) && !isError && status != "stopped" && r.opts.observe.Controls && (r.controls == "" || r.controlsOld) {
		r.addControls()
	}
	if r.controlsCode != "" && !isError {
		state["controls_error"] = r.controlsCode
	}
	if r.stopCode == "CAPTURE_INVALID" {
		state["recovery"] = "Check that the intended window is visible and in scope, then issue an observe-only request with its expected window. Verify any prior effects before sending further input."
	}
	content := []any{}
	if r.v.scoped(r.ctx) {
		state["scope_enforcement"] = true
		state["scope_mode"] = "enforced"
		if r.generation != r.v.scopes.Generation() || !haveFinal || !r.inScope(finalWin) {
			r.frame, r.controls = nil, ""
		}
	}
	if r.controls != "" && !isError && !r.controlsOld {
		state["controls"] = r.controls
	}
	if r.frame != nil && !isError && !r.frameAfterInput {
		mime := r.frame.mime
		if mime == "" {
			mime = "image/png"
		}
		content = append(content, map[string]any{"type": "image", "data": r.frame.data, "mimeType": mime})
		obs := map[string]any{"hash": r.frame.hash, "captured_at": r.frame.capturedAt.UTC().Format(time.RFC3339Nano),
			"mode": r.frame.mode, "mime": mime, "bytes": r.frame.bytes}
		if r.frame.space != nil {
			obs["coordinate_space"] = r.frame.space.toMap()
			state["coordinate_space"] = r.frame.space.toMap()
		}
		if r.frame.health != nil {
			obs["pixel_health"] = r.frame.health.toMap()
			if code, _ := r.frame.health.reason(); code != "" {
				state["summary"] = state["summary"].(string) + "; frame: " + code
			}
		}
		if selection := r.frame.codec.toMap(); selection != nil {
			obs["codec_selection"] = selection
		}
		state["observation"] = obs
		state["image_width"], state["image_height"] = r.frame.width, r.frame.height
	}
	metadata, _ := json.Marshal(state)
	text := string(metadata)
	if isError && r.stopCause != nil {
		text = r.stopCode + ": " + r.stopCause.Error() + "\n" + text
	}
	content = append(content, map[string]any{"type": "text", "text": text})
	out := map[string]any{"content": content, "structuredContent": state}
	if isError {
		out["isError"] = true
	}
	return out
}

type fileCondition struct {
	path     string
	minBytes int64
}

func verifyApprovedFile(manager *policy.Manager, condition fileCondition) bool {
	return checkApprovedFile(manager, condition) == ""
}

// checkApprovedFile returns "" when the file exists inside the approved
// directories, or a code that tells the caller why it could not be confirmed.
// FILE_SCOPE_DENIED means the path was never checked: it is not evidence that
// the file is missing, so a model must confirm the save in the app instead.
func checkApprovedFile(manager *policy.Manager, condition fileCondition) string {
	if len(manager.Config().AllowedDirectories) == 0 {
		return "FILE_SCOPE_DENIED"
	}
	root, rel, confined, err := manager.OpenPathWithScope(condition.path)
	if err != nil {
		return "FILE_SCOPE_DENIED"
	}
	defer root.Close()
	if !confined {
		return "FILE_SCOPE_DENIED"
	}
	info, err := root.Stat(rel)
	switch {
	case err != nil:
		return "FILE_NOT_FOUND"
	case !info.Mode().IsRegular():
		return "FILE_NOT_REGULAR"
	case info.Size() < condition.minBytes:
		return "FILE_TOO_SMALL"
	}
	return ""
}

func fileVerifyMessage(code string) string {
	switch code {
	case "FILE_SCOPE_DENIED":
		return "verify file_exists could not check this path: it is outside the agent's allowed directories (not evidence the file is missing); confirm the save in the application window instead"
	case "FILE_NOT_FOUND":
		return "verify file_exists: no file at this path inside the allowed directories"
	case "FILE_NOT_REGULAR":
		return "verify file_exists: the path is not a regular file"
	case "FILE_TOO_SMALL":
		return "verify file_exists: the file is smaller than min_bytes"
	}
	return "verify condition file_exists was not met"
}

// summary is one compact line for the caller (FR-085): outcome, counts, and
// the first non-ready action with its code, so a model need not walk receipts.
func (r *v2Run) summary(status string, completed int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %d/%d", status, completed, len(r.actions))
	deferred := 0
	for _, rec := range r.receipts {
		if rec["settle_deferred"] == true {
			deferred++
		}
	}
	if deferred > 0 {
		fmt.Fprintf(&b, ", %d settles deferred", deferred)
	}
	for _, rec := range r.receipts {
		if rec["text_delivery"] == "unverified" {
			b.WriteString(", console text dispatched but acceptance unverified (read the value or observe the prompt before continuing, do not retype)")
			break
		}
	}
	if r.unchangedFrames > 0 {
		b.WriteString(", frame unchanged after typing (input was sent; capture may be stale: read the value or observe a region, do not retype)")
	}
	if r.shortDrags > 0 {
		fmt.Fprintf(&b, ", short drag under %d px (some applications ignore it: observe, then drag at least %d screen pixels or zoom in)", minDragDistance, minDragDistance)
	}
	if r.unchangedDrags > 0 {
		b.WriteString(", frame unchanged after drag (input was sent; observe before repeating it)")
	}
	if r.stopCode != "" && r.failed > 0 && r.failed <= len(r.actions) {
		kind, _ := r.actions[r.failed-1]["type"].(string)
		fmt.Fprintf(&b, "; action %d %s: %s", r.failed, kind, r.stopCode)
	}
	return b.String()
}

// finalObservation retries the closing frame while the window is still
// changing (a dialog closing, a repaint racing the capture), up to a short
// bound; it never sends input.
func (r *v2Run) finalObservation() (*desktopFrame, error) {
	deadline := time.Now().Add(1200 * time.Millisecond)
	for {
		frame, _, err := r.observe(r.opts.observe)
		if err == nil || !(errors.Is(err, computer.ErrWindowChanging) || errors.Is(err, errDesktopFocusChanged)) || time.Now().After(deadline) {
			return frame, err
		}
		if sleepErr := sleepCtx(r.ctx, 100*time.Millisecond); sleepErr != nil {
			return nil, err
		}
	}
}
