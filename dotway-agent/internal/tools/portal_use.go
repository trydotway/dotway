package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"slices"
	"strings"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/policy"
)

// GNOME on Wayland gives a program neither the list of windows nor the one in
// front, and no way to bring a window forward. So desktop_use works there with
// what the person allowed: pictures of one display, and mouse and keyboard on
// the same display. In place of a window identity stands the picture that the
// AI saw last: a click goes out only if its place still looks the same, and
// keys only where the AI clicked before.

const (
	portalBatchLimit   = 15 * time.Second
	portalPersonQuiet  = 800 * time.Millisecond // the person let go of mouse and keyboard
	portalPersonWait   = 3 * time.Second
	portalPersonSlack  = 300 * time.Millisecond // a busy desktop counts input of Dotway late
	portalCheckEvery   = 250 * time.Millisecond
	portalClickRest    = 150 * time.Millisecond
	portalKeyRest      = 40 * time.Millisecond
	portalFinalRest    = 350 * time.Millisecond
	portalOpenRest     = 1500 * time.Millisecond
	portalLookInterval = 400 * time.Millisecond
	portalViewLimit    = 2 * time.Minute // then the AI looks again
)

var (
	errPlaceChanged  = errors.New("the screen no longer looks like the picture you saw at this place; look at the new picture and give the place again")
	errNoPicture     = errors.New("take a picture first (screen_capture, or look picture); without it Dotway cannot tell whether the place is still the one you mean")
	errKeysNowhere   = errors.New("click the field or window that should get the keys first, in this call or right before it. This desktop does not tell programs which window has the keyboard")
	errSystemKey     = errors.New("this shortcut belongs to the desktop, not to a program. It is not sent")
	errPersonActive  = errors.New("the person is using the mouse or keyboard now; wait and try again")
	errPersonTookIt  = errors.New("the person used the mouse or keyboard, so Dotway stopped")
	errOtherDisplay  = errors.New("the person allowed mouse and keyboard on another display than the pictures. They can choose the same one again: dotway computer-use input forget, then ask")
	errScaledDisplay = errors.New("input on a scaled display is not supported yet: its positions and pixels differ")
)

// portalCall reports whether this tool works through the portals of the
// desktop. It is false on every other system.
func (v *visionRuntime) portalCall(ctx context.Context, name string) bool {
	if v.shares == nil {
		return false
	}
	switch name {
	case "screen.capture", "screen.capture_region":
		return v.shares.ScreenShareRoute(computer.WithPortalDisplayObservation(ctx))
	case "desktop.use":
		return v.inputs != nil && v.inputs.InputShareRoute(computer.WithPortalInput(ctx))
	}
	return false
}

func (v *visionRuntime) pendingKind() permissionKind {
	v.permission.mu.Lock()
	defer v.permission.mu.Unlock()
	if v.permission.flow == nil {
		return permitScreen
	}
	return v.permission.flow.kind
}

type portalAction struct {
	raw     map[string]any
	kind    string
	devices computer.InputDevices
	observe observeSpec
	window  bool // observe one window, with a permission of its own
}

type portalBatch struct {
	v       *visionRuntime
	args    map[string]any
	opts    v2Options
	actions []portalAction
	devices computer.InputDevices
	screen  bool // needs pictures of the display
	window  bool
	final   bool

	shared                  computer.HeldInputShare // one consent for this call only: pictures and input
	inputOwner, windowOwner computer.ScreenShareOwner
	inputHeld               computer.HeldInputShare
	windowHeld              computer.HeldScreenShare
}

// Steps that need a list of windows, or programs that tell their controls.
var portalMissing = map[string]string{
	"activate":     "GNOME on Wayland does not let a program bring a window forward. Take a picture and click the window or its icon in the dock; for a program that does not run yet use open",
	"list_windows": "GNOME on Wayland does not tell programs which windows there are. Take a picture instead",
	"press":        "controls cannot be pressed by name on this desktop. Take a picture and click X Y",
	"invoke":       "controls cannot be pressed by name on this desktop. Take a picture and click X Y",
	"background":   "GNOME on Wayland has no way to work in a window behind another one",
	"move_window":  "GNOME on Wayland does not let a program move windows. Drag the title bar instead",
	"session":      "sessions are not available on this desktop",
}

func (v *visionRuntime) parsePortalBatch(args map[string]any) (*portalBatch, error) {
	if contract, err := desktopInteger(args, "contract"); err != nil || contract != 2 {
		return nil, fmt.Errorf("%w: this desktop takes contract 2 only. No input sent", computer.ErrUnavailable)
	}
	refuse := func(i int, kind, why string) error {
		return fmt.Errorf("action %d, %s: %w: %s. No input sent", i+1, kind, computer.ErrUnavailable, why)
	}
	// What this desktop cannot do comes first: the answer names another way.
	list, _ := args["actions"].([]any)
	for i, item := range list {
		raw, _ := item.(map[string]any)
		kind, _ := raw["type"].(string)
		if why := portalMissing[kind]; why != "" {
			return nil, refuse(i, kind, why)
		}
		if raw != nil && namedClick(raw) {
			return nil, refuse(i, kind, "words and numbers of controls cannot be clicked on this desktop. Take a picture and click X Y")
		}
	}
	opts, actions, err := parseDesktopUseV2(v, args)
	if err != nil {
		return nil, err
	}
	b := &portalBatch{v: v, args: args, opts: opts}
	if _, explicit := args["timeout_ms"]; !explicit {
		b.opts.timeout = max(opts.timeout, portalBatchLimit)
	}
	if opts.expectedScope != "" || opts.expectedWindow != nil {
		return nil, fmt.Errorf("%w: this desktop does not tell which window is in front, so expected_scope and expected_window cannot be kept. No input sent", computer.ErrUnavailable)
	}
	for i, raw := range actions {
		a := portalAction{raw: raw}
		a.kind, _ = raw["type"].(string)
		if scope, _ := raw["scope_id"].(string); scope != "" {
			return nil, refuse(i, a.kind, "this desktop has no scope_id")
		}
		if condition, ok := raw["verify"]; ok {
			if kind, _, _ := parseCondition(condition, false); kind != "file_exists" {
				return nil, refuse(i, a.kind, "verify "+kind+" needs a window; look at the picture that comes back instead")
			}
		}
		switch a.kind {
		case "click", "move", "scroll", "drag", "stroke":
			a.devices = computer.InputPointer
			if mods, _ := parseClickModifiers(raw); mods != 0 {
				if mods&computer.ModMeta != 0 {
					return nil, refuse(i, a.kind, "the Super key belongs to the desktop")
				}
				a.devices |= computer.InputKeyboard
			}
		case "key", "type":
			a.devices = computer.InputKeyboard
			if a.kind == "key" {
				chord, keyErr := computer.ParseKeyChord(raw["keys"].(string))
				if keyErr != nil {
					return nil, refuse(i, a.kind, keyErr.Error())
				}
				if portalSystemKey(chord) {
					return nil, fmt.Errorf("action %d, key %s: SYSTEM_SHORTCUT: %w", i+1, chord, errSystemKey)
				}
			}
		case "open":
			app, _ := raw["app"].(string)
			if strings.Contains(strings.ToLower(app), "dotway") {
				return nil, refuse(i, a.kind, "Dotway does not open itself")
			}
			if _, ok := raw["expect_title"]; ok {
				return nil, refuse(i, a.kind, "expect_title needs the title of a window; look at the picture that comes back instead")
			}
		case "wait_for":
			kind, _, _ := parseCondition(raw["condition"], true)
			if kind != "window_in_scope" && kind != "region_change" && kind != "region_stable" {
				return nil, refuse(i, a.kind, "waiting for "+kind+" needs a window or its text. Use region_change or region_stable, or look again")
			}
			b.screen = b.screen || kind != "window_in_scope"
		case "verify":
			if kind, _, _ := parseCondition(raw["condition"], false); kind != "file_exists" {
				return nil, refuse(i, a.kind, "verify "+kind+" needs a window; look at the picture that comes back instead")
			}
		case "observe":
			a.observe, _ = parseObserve(raw)
			if a.observe.Control != 0 || a.observe.Text != "" {
				return nil, refuse(i, a.kind, "parts cannot be named by controls or words on this desktop. Give a region")
			}
			mode, _ := raw["mode"].(string)
			a.window = mode == "window" && !a.observe.Controls
			b.window = b.window || a.window
			b.screen = b.screen || !a.window && a.observe.Mode != "none"
		default:
			return nil, refuse(i, a.kind, "it is not available on this desktop")
		}
		b.devices |= a.devices
		b.actions = append(b.actions, a)
	}
	if opts.observe.Control != 0 || opts.observe.Text != "" {
		return nil, fmt.Errorf("%w: parts cannot be named by controls or words on this desktop. Give a region", computer.ErrUnavailable)
	}
	_, asked := args["observe"]
	b.final = opts.observe.Mode != "none" && (asked || !b.actions[len(b.actions)-1].window)
	b.screen = b.screen || b.final || b.devices != 0
	return b, nil
}

// portalSystemKey: shortcuts that GNOME takes for itself, by their defaults.
// Shortcuts inside of a program, like Ctrl+S or Alt+F, go through.
func portalSystemKey(k computer.KeyChord) bool {
	function := len(k.Key) >= 2 && k.Key[0] == 'f' && k.Key[1] >= '1' && k.Key[1] <= '9'
	alt, ctrl := k.Mods&computer.ModAlt != 0, k.Mods&computer.ModCtrl != 0
	return k.Mods&computer.ModMeta != 0 || alt && ctrl ||
		alt && (function || slices.Contains([]string{"tab", "escape", "space", "backquote"}, k.Key))
}

// portalUse asks for what the steps need, one permission after the other, and
// then runs them. Every permission is checked before anything is sent.
func (v *visionRuntime) portalUse(ctx context.Context, args map[string]any) (any, error) {
	b, err := v.parsePortalBatch(args)
	if err != nil {
		return nil, err
	}
	run := func(ctx context.Context) (any, error) {
		return v.withControlIndicator(ctx, "desktop.use", args, func(ctx context.Context, _ map[string]any) (any, error) {
			return b.run(ctx)
		})
	}
	if b.devices != 0 {
		next := run
		run = func(ctx context.Context) (any, error) {
			if b.shared != nil {
				if err := inputAllowed(b.shared.Grant().Devices, b.devices); err != nil {
					return nil, err
				}
				owner, err := v.screenShareOwner(ctx, permitInput)
				if err != nil {
					return nil, err
				}
				b.inputOwner, b.inputHeld = owner, b.shared
				return next(ctx)
			}
			return v.withPermission(ctx, permitInput, b.devices, func(ctx context.Context, owner computer.ScreenShareOwner, held computer.HeldScreenShare) (any, error) {
				b.inputOwner = owner
				b.inputHeld, _ = held.(computer.HeldInputShare)
				return next(ctx)
			})
		}
	}
	if b.window {
		next := run
		run = func(ctx context.Context) (any, error) {
			return v.withPermission(ctx, permitWindow, 0, func(ctx context.Context, owner computer.ScreenShareOwner, held computer.HeldScreenShare) (any, error) {
				b.windowOwner, b.windowHeld = owner, held
				return next(ctx)
			})
		}
	}
	if b.screen {
		next := run
		run = func(ctx context.Context) (any, error) {
			return v.withPermission(ctx, permitScreen, 0, func(ctx context.Context, owner computer.ScreenShareOwner, held computer.HeldScreenShare) (any, error) {
				b.shared, _ = held.(computer.HeldInputShare)
				return next(computer.WithScreenShareKept(computer.WithScreenShare(ctx, owner, held)))
			})
		}
	}
	return run(ctx)
}

type portalRun struct {
	*portalBatch
	ctx      context.Context
	revision int64
	session  computer.InputSession
	display  image.Rectangle
	badge    int64

	// The last look of Dotway itself. Nil after everything that can change the
	// screen.
	now        *image.Gray
	nowDisplay image.Rectangle

	receipts []map[string]any
	effect   bool // something reached the desktop
	input    bool
	focus    bool // a click of this batch chose where keys go
	checked  time.Time

	frame   *desktopFrame
	status  string
	code    string
	cause   error
	failed  int
	told    computer.ToldWindow
	hasTold bool
}

func (b *portalBatch) run(ctx context.Context) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, b.opts.timeout)
	defer cancel()
	r := &portalRun{portalBatch: b, ctx: ctx, revision: b.v.computerUseRevision(), badge: b.v.portal.badges.Load()}
	defer r.end()
	for i, a := range b.actions {
		started := time.Now()
		rec := map[string]any{"index": i + 1, "type": a.kind, "input_dispatched": false, "effect_dispatched": false}
		r.receipts = append(r.receipts, rec)
		code, err := r.step(a, rec)
		rec["duration_ms"], rec["state_epoch"], rec["finished_at"] = float64(time.Since(started).Microseconds())/1000, b.v.epoch, time.Now().UTC().Format(time.RFC3339Nano)
		if err != nil {
			if !r.effect && (errors.Is(err, computer.ErrInputShareAgain) || errors.Is(err, computer.ErrScreenShareAgain)) {
				return nil, err // the person is asked again, nothing has happened yet
			}
			r.stop(i, rec, code, err)
			break
		}
	}
	r.end()
	// Computer Use can go off after the last step. Then no picture leaves either.
	if r.status != "stopped" && (b.v.computerUseBlocked() || b.v.computerUseRevision() != r.revision) {
		r.status, r.failed, r.code, r.cause, r.frame = "stopped", 0, "COMPUTER_USE_DISABLED", computer.ErrComputerUseDisabled, nil
	}
	switch {
	case r.status == "" && b.final:
		r.look()
	case r.status == "blocked" && (r.code == "STALE_FRAME" || r.code == "FOCUS_UNKNOWN"):
		// The AI goes on with the picture that speaks against its step.
		code, cause := r.code, r.cause
		r.look()
		r.code, r.cause = code, cause
	}
	return r.answer(), nil
}

// end lets the input session wait for the next call, or ends it if anything
// speaks against that. One that the person did not let GNOME remember ends with
// its call.
func (r *portalRun) end() {
	session := r.session
	if r.session = nil; session == nil {
		return
	}
	if signalled(session.Ended()) {
		r.v.noteEnded(r.inputOwner)
	}
	if r.shared != nil && r.status != "stopped" {
		return // the last picture needs it too; the call closes it
	}
	// One that the portal refuses can belong to a portal that is gone. The next
	// batch then opens its own.
	if r.status == "stopped" || errors.Is(r.cause, computer.ErrUnavailable) || r.ctx.Err() != nil || r.inputHeld != nil || signalled(session.Ended()) || r.v.computerUseBlocked() || r.v.computerUseRevision() != r.revision {
		_ = session.Close()
		return
	}
	r.v.parkInput(r.inputOwner, session)
}

func (r *portalRun) stop(i int, rec map[string]any, code string, err error) {
	sent := rec["input_dispatched"] == true || rec["effect_dispatched"] == true
	r.status, r.failed, r.cause = "blocked", i+1, err
	rec["phase"] = phaseBlocked
	if sent {
		r.status, rec["phase"] = "outcome_unknown", phaseUnknown
	}
	switch {
	case errors.Is(err, errPersonTookIt), errors.Is(err, computer.ErrComputerUseDisabled):
		r.status = "stopped"
	}
	if code == "" {
		code = portalCode(err)
	}
	r.code, rec["code"], rec["message"] = code, code, err.Error()
	for j := i + 1; j < len(r.actions); j++ {
		r.receipts = append(r.receipts, map[string]any{"index": j + 1, "type": r.actions[j].kind, "phase": phaseSkipped, "input_dispatched": false, "effect_dispatched": false})
	}
}

func portalCode(err error) string {
	for _, known := range []struct {
		err  error
		code string
	}{
		{errPlaceChanged, "STALE_FRAME"}, {errNoPicture, "STALE_FRAME"}, {errKeysNowhere, "FOCUS_UNKNOWN"}, {errPersonActive, "PERSON_ACTIVE"},
		{errPersonTookIt, "PERSON_ACTIVE"}, {errOtherDisplay, "WRONG_DISPLAY"}, {errScaledDisplay, "UNAVAILABLE"}, {computer.ErrTextNotTaken, "TEXT_NOT_TAKEN"},
		{computer.ErrOutsideShare, "TARGET_OUTSIDE_WINDOW"}, {errGuardedWindow, "PROTECTED_WINDOW_OPEN"}, {context.DeadlineExceeded, "DEADLINE_EXCEEDED"},
		{context.Canceled, "CANCELED"},
	} {
		if errors.Is(err, known.err) {
			return known.code
		}
	}
	for _, code := range []string{"TEXT_NEEDS_CLIPBOARD", "CLIPBOARD_SECRET"} {
		if strings.Contains(err.Error(), code) {
			return code
		}
	}
	return desktopScopeCode(err, "NATIVE_ACTION_FAILED")
}

func (r *portalRun) step(a portalAction, rec map[string]any) (string, error) {
	if err := r.allowed(); err != nil {
		return "", err
	}
	var err error
	switch a.kind {
	case "open":
		err = r.open(a, rec)
	case "observe":
		return "", r.observe(a, rec)
	case "verify":
		return r.verifyFile(a.raw["condition"], rec)
	case "wait_for":
		return r.wait(a, rec)
	default:
		err = r.send(a, rec)
	}
	if err != nil {
		return "", err
	}
	rec["phase"] = phaseDispatched
	if condition, ok := a.raw["verify"]; ok {
		return r.verifyFile(condition, rec)
	}
	return "", nil
}

// allowed runs before every step, and as often as useful between the events
// of one.
func (r *portalRun) allowed() error {
	if err := r.ctx.Err(); err != nil {
		if cause := context.Cause(r.ctx); cause != nil {
			return cause
		}
		return err
	}
	if r.v.computerUseBlocked() || r.v.computerUseRevision() != r.revision {
		return computer.ErrComputerUseDisabled
	}
	if time.Since(r.checked) < portalCheckEvery {
		return nil
	}
	r.checked = time.Now()
	if err := r.v.backend.CheckCaptureSession(r.ctx); err != nil {
		return err // locked
	}
	if r.session == nil || r.session.Sent().IsZero() {
		return nil
	}
	// Input that is not from this session. While Dotway itself types without a
	// pause the two cannot be told apart; Stop on the badge works then.
	if idle, err := r.v.inputs.PersonIdle(r.ctx); err == nil && idle+portalPersonSlack < time.Since(r.session.Sent()) {
		return errPersonTookIt
	}
	return nil
}

func (r *portalRun) sent(rec map[string]any) {
	r.effect, r.input, r.now = true, true, nil
	rec["input_dispatched"], rec["effect_dispatched"] = true, true
	r.v.invalidateFrame()
}

var errGuardedWindow = errors.New("PROTECTED_WINDOW_OPEN")

// begin opens the session of this batch, after everything that can speak
// against input was checked.
func (r *portalRun) begin() error {
	windows, err := r.v.inputs.DesktopWindows(r.ctx)
	if err != nil {
		return fmt.Errorf("cannot tell whether a window is open that must not get input: %w", err)
	}
	if w, ok := windows.Guarded(); ok {
		return fmt.Errorf("%w: %s. Only the person can use it; go on when it is closed", errGuardedWindow, w.Guarded)
	}
	r.told, r.hasTold = windows.Active()
	if r.session != nil {
		return nil
	}
	session := r.v.takeInput(r.ctx, r.inputOwner)
	if session != nil && !session.Grant().Devices.Has(r.devices) {
		_ = session.Close()
		session = nil
	}
	defer func() {
		if session != nil && r.session == nil {
			_ = session.Close()
		}
	}()
	for end := time.Now().Add(portalPersonWait); ; {
		idle, err := r.v.inputs.PersonIdle(r.ctx)
		if err != nil || idle >= portalPersonQuiet || session != nil && idle+portalPersonSlack >= time.Since(session.Sent()) {
			break // nobody, or only Dotway itself
		}
		if time.Now().After(end) {
			return errPersonActive
		}
		if err := sleepCtx(r.ctx, portalPersonQuiet-idle); err != nil {
			return err
		}
	}
	if session == nil {
		if session, err = r.v.inputs.OpenInput(r.ctx, r.inputOwner, r.inputHeld); err != nil {
			session = nil
			return err
		}
		if err := inputAllowed(session.Grant().Devices, r.devices); err != nil {
			return err
		}
	}
	r.session = session
	b := session.Display().Bounds
	r.display = image.Rect(b.X, b.Y, b.X+b.Width, b.Y+b.Height)
	return nil
}

func outsideShare(p image.Point) error {
	return fmt.Errorf("%w: %d, %d", computer.ErrOutsideShare, p.X, p.Y)
}

func (r *portalRun) place(a portalAction, p image.Point) (image.Point, error) {
	if space, _ := a.raw["space"].(string); space != "image" {
		return p, nil
	}
	view := r.v.portal.of(r.ctx)
	if view == nil || view.space == nil {
		return p, errNoPicture
	}
	at, ok := view.space.toScreen(p)
	if !ok {
		return p, fmt.Errorf("%w: %d, %d is outside of the picture", computer.ErrOutsideShare, p.X, p.Y)
	}
	return at, nil
}

func (r *portalRun) send(a portalAction, rec map[string]any) error {
	if err := r.begin(); err != nil {
		return err
	}
	ctx := computer.WithInputCheck(r.ctx, func(context.Context, *image.Point) error { return r.allowed() })
	switch a.kind {
	case "key", "type":
		if err := r.ready(); err != nil {
			return err
		}
		if a.kind == "key" {
			return r.keys(ctx, a, rec)
		}
		return r.typed(ctx, a, rec)
	}
	var places []image.Point
	switch a.kind {
	case "drag":
		from, _ := parsePair(a.raw["from"], "from")
		to, _ := parsePair(a.raw["to"], "to")
		places = []image.Point{from, to}
	case "stroke":
		points, _ := a.raw["points"].([]any)
		for _, raw := range points {
			p, _ := parsePair(raw, "point")
			places = append(places, p)
		}
	default:
		p, _ := desktopPoint(a.raw)
		places = []image.Point{p}
	}
	for i := range places {
		var err error
		if places[i], err = r.place(a, places[i]); err != nil {
			return err
		}
	}
	check := places
	if a.kind == "drag" || a.kind == "stroke" {
		check = places[:1] // the way of a drag may change
		for _, p := range places {
			if !p.In(r.display) {
				return outsideShare(p)
			}
		}
	}
	if err := r.ready(check...); err != nil {
		return err
	}
	// The picture had no badge, so a place can be below it. The badge steps
	// aside for the pointer, and only for this moment.
	if err := computer.LetThrough(ctx, true); err != nil {
		return fmt.Errorf("%w: the badge could not make room for the pointer", computer.ErrUnavailable)
	}
	defer func() { _ = computer.LetThrough(context.WithoutCancel(ctx), false) }()
	return r.point(ctx, a, places, rec)
}

// point sends a pointer step. Everything pressed is let go in any case.
func (r *portalRun) point(ctx context.Context, a portalAction, places []image.Point, rec map[string]any) error {
	note := func(err error) error {
		if err == nil || !errors.Is(err, computer.ErrInputNotSent) {
			r.sent(rec)
		}
		return err
	}
	if err := note(r.session.Move(ctx, places[0].X, places[0].Y)); err != nil {
		return err
	}
	rec["screen_point"] = []int{places[0].X, places[0].Y}
	if err := sleepCtx(ctx, 30*time.Millisecond); err != nil {
		return err
	}
	rest := portalClickRest
	switch a.kind {
	case "click":
		button, _ := v2String(a.raw, "button", "left")
		count, _ := v2Int(a.raw, "count", 1, 1, 3)
		mods, _ := parseClickModifiers(a.raw)
		click := func(ctx context.Context) error {
			for n := range count {
				if n > 0 {
					if err := sleepCtx(ctx, 60*time.Millisecond); err != nil {
						return err
					}
				}
				if err := note(r.session.Button(ctx, button, true)); err != nil {
					return err
				}
				pressed := sleepCtx(ctx, 30*time.Millisecond)
				if err := errors.Join(note(r.session.Button(ctx, button, false)), pressed); err != nil {
					return err
				}
			}
			return nil
		}
		if err := r.session.WithModifiers(ctx, mods, click); err != nil {
			return err
		}
		r.focus = true
		r.v.portal.clicked(r.ctx, r.badge)
	case "scroll":
		dx, _ := v2Int(a.raw, "dx", 0, -120, 120)
		dy, _ := v2Int(a.raw, "dy", 0, -120, 120)
		if err := note(r.session.Scroll(ctx, dx, dy)); err != nil {
			return err
		}
	case "drag", "stroke":
		path := places
		hold := 50
		if a.kind == "drag" {
			steps, _ := v2Int(a.raw, "steps", 12, 2, 64)
			hold, _ = v2Int(a.raw, "hold_ms", 50, 0, 500)
			path = interpolateDrag(places[0], places[1], steps)
		}
		err := note(r.session.Button(ctx, "left", true))
		if err == nil {
			err = sleepCtx(ctx, time.Duration(hold)*time.Millisecond)
		}
		for _, p := range path[1:] {
			if err != nil {
				break
			}
			if err = note(r.session.Move(ctx, p.X, p.Y)); err == nil {
				err = sleepCtx(ctx, 12*time.Millisecond)
			}
		}
		if err == nil {
			err = sleepCtx(ctx, time.Duration(hold)*time.Millisecond)
		}
		if err = errors.Join(err, note(r.session.Button(ctx, "left", false))); err != nil {
			return err
		}
	}
	return r.rest(a, rest)
}

func (r *portalRun) rest(a portalAction, d time.Duration) error {
	if a.raw["settle"] != nil || r.opts.settle != defaultSettle {
		if o, err := parseSettle(a.raw["settle"], r.opts.settle); err == nil {
			d = max(d, o.Min)
		}
	}
	return sleepCtx(r.ctx, d)
}

func (r *portalRun) keys(ctx context.Context, a portalAction, rec map[string]any) error {
	chord, err := computer.ParseKeyChord(a.raw["keys"].(string))
	if err != nil {
		return err
	}
	shortcuts, _ := a.raw["platform_shortcuts"].(bool)
	chord = chord.PlatformShortcut("linux", shortcuts)
	repeat, _ := v2Int(a.raw, "repeat", 1, 1, 100)
	rec["keys"] = chord.String()
	for range repeat {
		err := r.session.Key(ctx, chord)
		if err == nil || !errors.Is(err, computer.ErrInputNotSent) {
			r.sent(rec)
		}
		if err != nil {
			return err
		}
	}
	return r.rest(a, portalKeyRest)
}

// Terminals paste with Shift: Ctrl+V is a character there.
var portalTerminals = []string{"gnome-terminal-server", "gnome-terminal-", "kgx", "gnome-console", "ptyxis", "tilix", "konsole", "xterm", "alacritty", "kitty", "foot", "terminator", "xfce4-terminal"}

func (r *portalRun) typed(ctx context.Context, a portalAction, rec map[string]any) error {
	newline, _ := v2String(a.raw, "newline", "enter")
	tab, _ := v2String(a.raw, "tab", "key")
	commit, _ := v2String(a.raw, "commit", "none")
	if r.focus {
		// The click that chose the field also brought its window forward.
		if windows, err := r.v.inputs.DesktopWindows(r.ctx); err == nil {
			r.told, r.hasTold = windows.Active()
		}
	}
	paste := computer.KeyChord{Mods: computer.ModCtrl, Key: "v"}
	if r.hasTold && slices.Contains(portalTerminals, r.told.Process) {
		paste.Mods |= computer.ModShift
	}
	segments := splitTypeSegments(a.raw["text"].(string), newline, tab, commit)
	for i, segment := range segments {
		var err error
		if segment.key != "" {
			err = r.session.Key(ctx, computer.KeyChord{Key: segment.key, Mods: segment.mods})
		} else {
			var how computer.TypedText
			how, err = r.session.Type(ctx, segment.text, paste)
			if how.Way == "clipboard" {
				rec["text_way"] = "clipboard"
				if how.ClipboardLost {
					rec["clipboard_replaced"] = true
				}
			}
		}
		if err == nil || !errors.Is(err, computer.ErrInputNotSent) {
			r.sent(rec)
		}
		if err != nil {
			return err
		}
		rec["segments"] = i + 1
	}
	return r.rest(a, portalKeyRest)
}

func (r *portalRun) open(a portalAction, rec map[string]any) error {
	app, _ := a.raw["app"].(string)
	launcher, ok := r.v.backend.(computer.AppLauncher)
	if !ok {
		return computer.ErrUnavailable
	}
	identity, err := launcher.LaunchApp(r.ctx, app)
	if err != nil {
		return err
	}
	r.effect, r.now, r.focus = true, nil, false
	r.v.portal.clicked(r.ctx, -1) // the new window takes the keyboard
	r.v.invalidateFrame()
	rec["effect_dispatched"], rec["app_identity"] = true, identity
	rec["note"] = "started; this desktop does not tell when its window is there, so look at the picture"
	return r.rest(a, portalOpenRest)
}

func (r *portalRun) verifyFile(raw any, rec map[string]any) (string, error) {
	_, value, _ := parseCondition(raw, false)
	code := "FILE_SCOPE_DENIED"
	if manager, err := policy.Global(); err == nil {
		code = checkApprovedFile(manager, value.(fileCondition))
	}
	if code != "" {
		return code, errors.New(fileVerifyMessage(code))
	}
	rec["phase"] = phaseVerified
	return "", nil
}

func (r *portalRun) wait(a portalAction, rec map[string]any) (string, error) {
	kind, value, _ := parseCondition(a.raw["condition"], true)
	rec["phase"] = phaseCompleted
	if kind == "window_in_scope" {
		return "", nil
	}
	timeout, _ := v2Int(a.raw, "timeout_ms", 5000, 100, 30_000)
	var part *image.Rectangle
	if rect, ok := value.(image.Rectangle); ok {
		part = &rect
	}
	before, same := "", 0
	for end := time.Now().Add(time.Duration(timeout) * time.Millisecond); ; {
		img, _, err := r.v.portalPicture(r.ctx, part)
		if err != nil {
			return "", err
		}
		hash := fingerprintDesktopImage(img)
		clearPicture(img)
		if before != "" {
			if kind == "region_change" && hash != before {
				return "", nil
			}
			if same++; hash != before {
				same = 0
			}
			if kind == "region_stable" && same >= 1 {
				return "", nil
			}
		}
		if kind == "region_stable" || before == "" {
			before = hash
		}
		if time.Now().After(end) {
			return "WAIT_TIMEOUT", errors.New("wait_for " + kind + " timed out")
		}
		if err := sleepCtx(r.ctx, portalLookInterval); err != nil {
			return "", err
		}
		if err := r.allowed(); err != nil {
			return "", err
		}
	}
}

func (r *portalRun) observe(a portalAction, rec map[string]any) error {
	if a.observe.Mode == "none" {
		rec["phase"] = phaseCompleted
		return nil
	}
	var err error
	if a.window {
		r.frame, err = r.v.portalWindowFrame(r.ctx, a.observe, r.windowOwner, r.windowHeld)
	} else {
		r.frame, err = r.picture(a.observe)
	}
	if err != nil {
		return err
	}
	rec["phase"], rec["hash"], rec["observation_mode"] = phaseCompleted, r.frame.hash, r.frame.mode
	return nil
}

func (r *portalRun) picture(spec observeSpec) (*desktopFrame, error) {
	var part *image.Rectangle
	if spec.Mode == "region" {
		rect := spec.Region
		if spec.Image {
			view := r.v.portal.of(r.ctx)
			if view == nil || view.space == nil {
				return nil, errNoPicture
			}
			from, ok := view.space.toScreen(rect.Min)
			to, inside := view.space.toScreen(rect.Max.Sub(image.Pt(1, 1)))
			if !ok || !inside {
				return nil, fmt.Errorf("%w: the part is outside of the picture", computer.ErrOutsideShare)
			}
			rect = image.Rectangle{Min: from, Max: to.Add(image.Pt(1, 1))}
		}
		part = &rect
	}
	return r.v.portalFrame(r.ctx, spec, part)
}

func (r *portalRun) look() {
	if r.effect {
		if err := sleepCtx(r.ctx, max(portalFinalRest, r.opts.settle.Min)); err != nil {
			return
		}
	}
	frame, err := r.picture(r.opts.observe)
	if err != nil {
		r.code, r.cause = portalCode(err), err
		if !r.effect {
			r.status, r.failed = "blocked", len(r.actions)
		}
		return
	}
	r.frame = frame
}

func (r *portalRun) answer() map[string]any {
	status := r.status
	if status == "" {
		status = "ready"
	}
	completed := 0
	for _, rec := range r.receipts {
		if rec["phase"] != phaseSkipped && rec["phase"] != phaseBlocked {
			completed++
		}
	}
	state := map[string]any{
		"status": status, "contract": 2, "completed": completed, "verified": 0, "receipts": r.receipts,
		"input_dispatched": r.input, "effect_dispatched": r.effect, "retryable": status == "blocked" && !r.effect, "state_epoch": r.v.epoch,
		"summary": fmt.Sprintf("%s %d/%d", status, completed, len(r.actions)),
		"desktop": "gnome_wayland", "window_known": r.hasTold,
	}
	if r.hasTold {
		state["told_window"] = map[string]any{"app": r.told.App, "title": r.told.Title, "process_name": r.told.Process, "source": "accessibility"}
	}
	if r.code != "" {
		state["code"] = r.code
		if r.failed > 0 {
			state["failed_action"] = r.failed
		} else if status != "stopped" {
			state["observation_error"] = r.code
		}
		state["summary"] = state["summary"].(string) + "; " + r.code
	}
	if needsControls(r.opts.observe) || r.opts.observe.Controls {
		state["controls_error"] = "UNAVAILABLE"
	}
	content := []any{}
	if f := r.frame; f != nil {
		content = append(content, map[string]any{"type": "image", "data": f.data, "mimeType": f.mime})
		seen := map[string]any{"hash": f.hash, "captured_at": f.capturedAt.UTC().Format(time.RFC3339Nano), "mode": f.mode, "mime": f.mime, "bytes": f.bytes}
		if f.space != nil {
			seen["coordinate_space"], state["coordinate_space"] = f.space.toMap(), f.space.toMap()
		}
		state["observation"], state["image_width"], state["image_height"] = seen, f.width, f.height
	}
	raw, _ := json.Marshal(state)
	text := string(raw)
	failed := status == "blocked" || status == "outcome_unknown"
	if failed && r.cause != nil {
		text = r.code + ": " + r.cause.Error() + "\n" + text
	}
	out := map[string]any{"content": append(content, map[string]any{"type": "text", "text": text}), "structuredContent": state}
	if failed {
		out["isError"] = true
	}
	return out
}

// portalFrame takes a picture for the AI and remembers what it saw.
func (v *visionRuntime) portalFrame(ctx context.Context, spec observeSpec, part *image.Rectangle) (*desktopFrame, error) {
	at := time.Now()
	img, display, err := v.portalPicture(ctx, part)
	if err != nil {
		return nil, err
	}
	defer clearPicture(img)
	shown := display
	mode := "display"
	if part != nil {
		shown, mode = *part, "region"
	}
	frame, err := v.encodePortal(ctx, img, spec, shown, mode, at)
	if err != nil {
		return nil, err
	}
	v.sawPart(ctx, img, display, shown, frame.space)
	return frame, nil
}

func (v *visionRuntime) encodePortal(ctx context.Context, img image.Image, spec observeSpec, shown image.Rectangle, mode string, at time.Time) (*desktopFrame, error) {
	b := img.Bounds()
	w, h := targetSize(b.Dx(), b.Dy(), spec.MaxEdge)
	if w != b.Dx() || h != b.Dy() {
		img = resizeArea(img, w, h)
	}
	quality := 80
	if spec.Format == "webp" {
		quality = 75
	}
	selection, err := resolveDesktopCodec(img, spec.Format, quality, spec.Auto)
	if err != nil {
		return nil, err
	}
	raw, mime, err := encodeDesktopImageResolved(ctx, img, selection, nil)
	if err != nil {
		return nil, err
	}
	return &desktopFrame{data: base64.StdEncoding.EncodeToString(raw), mode: mode, hash: fingerprintDesktopImage(img), capturedAt: at, epoch: v.epoch,
		width: w, height: h, bytes: len(raw), mime: mime, profile: selection.profileKey(), codec: selection, space: newCoordinateSpace(shown, w, h, v.epoch)}, nil
}

// portalWindowFrame is a picture of the one window that the person chose. Its
// places say nothing about the screen, so it has no coordinates for clicks.
func (v *visionRuntime) portalWindowFrame(ctx context.Context, spec observeSpec, owner computer.ScreenShareOwner, held computer.HeldScreenShare) (*desktopFrame, error) {
	at := time.Now()
	img, _, err := v.portalPicture(computer.WithScreenShareKept(computer.WithScreenShare(ctx, owner, held)), nil)
	if err != nil {
		return nil, err
	}
	defer clearPicture(img)
	frame, err := v.encodePortal(ctx, img, spec, img.Bounds(), "window", at)
	if err == nil {
		frame.space = nil
	}
	return frame, err
}

func (v *visionRuntime) portalPicture(ctx context.Context, part *image.Rectangle) (image.Image, image.Rectangle, error) {
	release, err := v.acquireCaptureSlot(ctx)
	if err != nil {
		return nil, image.Rectangle{}, err
	}
	defer release()
	var report computer.CaptureReport
	img, err := v.capturePixels(computer.WithCaptureReport(withFullDisplayCapture(ctx), &report), part, false)
	return img, report.Display, err
}

func clearPicture(img image.Image) {
	if rgba, ok := img.(*image.RGBA); ok && rgba != nil {
		clear(rgba.Pix)
	}
}

// portalCapabilities fills the answer for this desktop. It reports false on
// every other one.
func (v *visionRuntime) portalCapabilities(ctx context.Context, state map[string]any, granted bool) bool {
	if !v.portalCall(ctx, "desktop.use") {
		return false
	}
	switch {
	case v.computerUseBlocked():
		state["code"], state["reason"] = "UNAVAILABLE", "Computer Use is turned off locally on this device"
	case !granted:
		state["code"], state["reason"] = "COMPUTER_USE_DISABLED", "the device owner can turn on Computer Use for this device in the Dotway Portal"
	default:
		if err := v.backend.CheckCaptureSession(computer.WithPortalInput(ctx)); err != nil {
			state["code"], state["reason"] = desktopScopeCode(err, "UNAVAILABLE"), err.Error()
			break
		}
		state["available"], state["capture_backend"], state["keys"], state["drag"], state["damage_signal"] = true, "portal_screencast", true, true, "none"
		state["input_backend"], state["qualified"] = "portal_remote_desktop", false
		state["region_capture"], state["window_capture"] = true, "one window that the person chooses: actions [{\"type\":\"observe\",\"mode\":\"window\"}]"
		state["reason"] = "GNOME on Wayland. The person allows pictures of the whole display, mouse and keyboard in one dialog of GNOME, or pictures only. One window is asked about apart, and only for observe with mode window. " +
			"desktop_use takes open, click X Y, scroll, drag, type and key on a picture. It has no list of windows or controls and cannot bring a window forward"
	}
	return true
}
