package tools

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"slices"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

// portalStage is a desktop like GNOME on Wayland: pictures and input only
// through its dialogs, and no list of windows. The test plays the desktop, the
// person and the dialogs. Its display does not begin at 0, 0.
type portalStage struct {
	*permissionStage
	screens map[computer.ScreenShareOwner]bool
	grants  map[computer.ScreenShareOwner]computer.InputGrant
	asked   []string // the system dialogs, in order
	allowed computer.InputDevices

	screen  *image.RGBA
	windows computer.ToldWindows
	told    error
	idle    func() time.Duration
	onTop   bool  // the badge of a call takes no keyboard
	refused bool  // GNOME no longer knows the remembered input
	fail    error // the portal takes no event

	log      []string
	sessions []*portalFakeSession
	before   func(event string) // runs in front of every event
}

var portalDisplay = image.Rect(200, 100, 840, 500)

type portalFakeLease struct {
	goldenLease
	s *portalStage
}

func (l *portalFakeLease) Conceal(context.Context) error                       { return nil }
func (l *portalFakeLease) Reveal()                                             {}
func (l *portalFakeLease) PresentationCurrent(context.Context) bool            { return !l.closed.Load() }
func (l *portalFakeLease) Follow(context.Context) bool                         { return true }
func (l *portalFakeLease) Present(context.Context, computer.ControlMode) error { return nil }
func (l *portalFakeLease) LetThrough(_ context.Context, on bool) error {
	l.s.note(fmt.Sprintf("through %v", on))
	return nil
}

func (s *portalStage) BeginControl(ctx context.Context, r computer.ControlIndicatorRequest) (computer.ControlLease, error) {
	if r.Prompt != nil {
		return s.permissionStage.BeginControl(ctx, r)
	}
	l := &portalFakeLease{goldenLease: goldenLease{stop: make(chan struct{})}, s: s}
	if s.onTop {
		return &portalSignLease{portalFakeLease: l}, nil
	}
	return l, nil
}

// portalSignLease lies above all windows without the keyboard, until it becomes
// an ordinary window.
type portalSignLease struct {
	*portalFakeLease
	ordinary bool
}

func (l *portalSignLease) TookFocus() bool { return l.ordinary }

func (s *portalStage) CheckCaptureSession(context.Context) error {
	if s.locked.Load() {
		return computer.ErrProtectedSurface
	}
	return nil
}

func (s *portalStage) ScreenShareRoute(ctx context.Context) bool {
	return computer.PortalDisplayObservation(ctx)
}
func (s *portalStage) InputShareRoute(ctx context.Context) bool { return computer.PortalInput(ctx) }

func (s *portalStage) RememberedScreenShare(o computer.ScreenShareOwner) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Unix(1, 0), s.screens[o]
}

func (s *portalStage) RememberedInputShare(o computer.ScreenShareOwner) (computer.InputGrant, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	grant, ok := s.grants[o]
	return grant, ok
}

func (s *portalStage) ForgetScreenShare(_ context.Context, o computer.ScreenShareOwner) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for known := range s.screens {
		if known.File == o.File {
			delete(s.screens, known)
		}
	}
	return nil
}

func (s *portalStage) ForgetInputShare(_ context.Context, o computer.ScreenShareOwner) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for known := range s.grants {
		if known.File == o.File {
			delete(s.grants, known)
		}
	}
	return nil
}

func (s *portalStage) AskScreenShare(ctx context.Context, o computer.ScreenShareOwner) (computer.HeldScreenShare, error) {
	name := "screen"
	if o.Window {
		name = "window"
	}
	a, err := s.dialog(ctx, name)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if a.remember {
		s.screens[o] = true
	}
	s.open++
	return &permissionHeld{s: s.permissionStage, remember: a.remember}, nil
}

type portalHeldInput struct {
	permissionHeld
	grant   computer.InputGrant
	session *portalFakeSession // the consent is this session, as in GNOME
}

func (h *portalHeldInput) Grant() computer.InputGrant { return h.grant }
func (h *portalHeldInput) Close() error {
	h.s.mu.Lock()
	if h.session != nil {
		h.session.closed = true
	}
	h.s.mu.Unlock()
	return h.permissionHeld.Close()
}

func (s *portalStage) AskInputShare(ctx context.Context, o computer.ScreenShareOwner, devices computer.InputDevices) (computer.HeldInputShare, error) {
	a, err := s.dialog(ctx, "input "+strings.Join(devices.Names(), "+"))
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if a.off {
		devices = 0
	}
	grant := computer.InputGrant{Devices: devices, Clipboard: devices.Has(computer.InputKeyboard), Pictures: true, Since: time.Unix(2, 0)}
	if a.remember {
		s.grants[o] = grant
	}
	s.open++
	return &portalHeldInput{permissionHeld: permissionHeld{s: s.permissionStage, remember: a.remember}, grant: grant}, nil
}

func (s *portalStage) PicturesOnly(_ context.Context, input, screen computer.ScreenShareOwner) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if grant, ok := s.grants[input]; !ok || grant.Devices != 0 || !grant.Pictures {
		return computer.ErrScreenShareAgain
	}
	delete(s.grants, input)
	s.screens[screen] = true
	return nil
}

func (s *portalStage) dialog(ctx context.Context, name string) (dialogAnswer, error) {
	s.mu.Lock()
	s.dialogs++
	s.asked = append(s.asked, name)
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return dialogAnswer{}, ctx.Err()
	case a := <-s.answer:
		return a, a.err
	}
}

func (s *portalStage) DesktopWindows(context.Context) (computer.ToldWindows, error) {
	return s.windows, s.told
}
func (s *portalStage) PersonIdle(context.Context) (time.Duration, error) { return s.idle(), nil }

func (s *portalStage) OpenInput(_ context.Context, o computer.ScreenShareOwner, held computer.HeldInputShare) (computer.InputSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused {
		s.refused = false
		delete(s.grants, o)
		return nil, computer.ErrInputShareAgain
	}
	grant, ok := s.grants[o]
	if held != nil {
		grant, ok = held.Grant(), true
	}
	if !ok {
		return nil, computer.ErrInputShareAgain
	}
	session := &portalFakeSession{s: s, grant: grant, ended: make(chan struct{})}
	s.sessions = append(s.sessions, session)
	if given, ok := held.(*portalHeldInput); ok {
		given.session = session
	}
	return session, nil
}

func (s *portalStage) note(event string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, event)
}

// events returns what reached the desktop since the last call.
func (s *portalStage) events() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.log
	s.log = nil
	return out
}

func (s *portalStage) live() int {
	n := 0
	for _, session := range s.sessions {
		if !session.closed && !signalled(session.ended) {
			n++
		}
	}
	return n
}

type portalFakeSession struct {
	s      *portalStage
	grant  computer.InputGrant
	at     time.Time
	ended  chan struct{}
	closed bool
}

func (f *portalFakeSession) event(text string) error {
	if f.s.before != nil {
		f.s.before(text)
	}
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	if f.closed || signalled(f.ended) {
		return errors.Join(computer.ErrInputNotSent, computer.ErrUnavailable)
	}
	if f.s.fail != nil {
		return f.s.fail
	}
	// As the real session: a check before every event, but letting go always works.
	if f.s.blocked.Load() && !strings.HasSuffix(text, " false") && !strings.HasSuffix(text, " up") {
		return errors.Join(computer.ErrInputNotSent, computer.ErrComputerUseDisabled)
	}
	f.at = time.Now()
	f.s.log = append(f.s.log, text)
	return nil
}

func (f *portalFakeSession) Grant() computer.InputGrant { return f.grant }
func (f *portalFakeSession) Display() computer.Display {
	return computer.Display{Bounds: computer.Bounds{X: portalDisplay.Min.X, Y: portalDisplay.Min.Y, Width: portalDisplay.Dx(), Height: portalDisplay.Dy()}}
}
func (f *portalFakeSession) Move(_ context.Context, x, y int) error {
	return f.event(fmt.Sprintf("move %d,%d", x, y))
}
func (f *portalFakeSession) Button(_ context.Context, button string, down bool) error {
	return f.event(fmt.Sprintf("%s %v", button, down))
}
func (f *portalFakeSession) Scroll(_ context.Context, dx, dy int) error {
	return f.event(fmt.Sprintf("scroll %d,%d", dx, dy))
}
func (f *portalFakeSession) Key(_ context.Context, k computer.KeyChord) error {
	return f.event("key " + k.String())
}
func (f *portalFakeSession) WithModifiers(ctx context.Context, mods computer.Modifier, do func(context.Context) error) error {
	if mods == 0 {
		return do(ctx)
	}
	return errors.Join(f.event("modifiers down"), do(ctx), f.event("modifiers up"))
}
func (f *portalFakeSession) Type(_ context.Context, text string, paste computer.KeyChord) (computer.TypedText, error) {
	return computer.TypedText{Way: "keys"}, f.event("type " + text)
}
func (f *portalFakeSession) Sent() time.Time {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	return f.at
}
func (f *portalFakeSession) Ended() <-chan struct{} { return f.ended }
func (f *portalFakeSession) Close() error {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	f.closed = true
	return nil
}

type portalBackend struct {
	goldenBackend
	s *portalStage
}

func (b portalBackend) CheckCaptureSession(ctx context.Context) error {
	return b.s.CheckCaptureSession(ctx)
}

func (b portalBackend) Capture(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	b.s.mu.Lock()
	defer b.s.mu.Unlock()
	part := portalDisplay
	if region != nil {
		part = *region
	}
	if !part.In(portalDisplay) {
		return nil, computer.ErrOutsideShare
	}
	b.s.pictures++
	computer.ReportCapture(ctx, computer.CaptureReport{Display: portalDisplay})
	out := image.NewRGBA(image.Rectangle{Max: part.Size()})
	draw.Draw(out, out.Rect, b.s.screen, part.Min.Sub(portalDisplay.Min), draw.Src)
	return out, nil
}

// The desktop takes named keys and controls by words, so that the answers below
// come from the way under test.
func (b portalBackend) Key(context.Context, computer.KeyChord) error {
	return errors.New("not this way")
}

func (b portalBackend) Draw(context.Context, []image.Point) error { return errors.New("not this way") }

func (b portalBackend) LaunchApp(context.Context, string) (string, error) {
	b.s.note("launch")
	return "app", nil
}

func newPortalStage(t *testing.T) *portalStage {
	s := &portalStage{permissionStage: newPermissionStage(t), screens: map[computer.ScreenShareOwner]bool{}, grants: map[computer.ScreenShareOwner]computer.InputGrant{},
		screen: image.NewRGBA(image.Rectangle{Max: portalDisplay.Size()}), idle: func() time.Duration { return time.Hour }}
	s.v.backend, s.v.indicator, s.v.shares, s.v.inputs, s.v.scopes = portalBackend{s: s}, s, s, s, deviceGrant{}
	draw.Draw(s.screen, s.screen.Rect, image.NewUniform(color.RGBA{230, 230, 230, 255}), image.Point{}, draw.Src)
	// Writing all over: every place has something to compare.
	for y := 0; y < portalDisplay.Dy(); y += 8 {
		for x := 0; x < portalDisplay.Dx(); x += 12 {
			s.paint(image.Rect(x, y, x+4+(x*7+y*3)%5, y+3), 30)
		}
	}
	settles := portalLockSettles
	portalLockSettles = 5 * time.Millisecond
	t.Cleanup(func() { portalLockSettles = settles; s.v.releaseInput() })
	return s
}

func (s *portalStage) paint(r image.Rectangle, grey uint8) {
	s.mu.Lock()
	defer s.mu.Unlock()
	draw.Draw(s.screen, r, image.NewUniform(color.RGBA{grey, grey, grey, 255}), image.Point{}, draw.Src)
}

// grant is the memory of GNOME after the person allowed this.
func (s *portalStage) grant(devices computer.InputDevices) {
	s.t.Helper()
	for _, kind := range []permissionKind{permitScreen, permitInput} {
		owner, err := s.v.screenShareOwner(s.ctx, kind)
		if err != nil {
			s.t.Fatal(err)
		}
		s.mu.Lock()
		if kind == permitScreen {
			s.screens[owner] = true
		} else if devices != 0 {
			s.grants[owner] = computer.InputGrant{Devices: devices, Clipboard: true, Since: time.Unix(2, 0)}
		}
		s.mu.Unlock()
	}
}

func (s *portalStage) use(ctx context.Context, observe any, actions ...map[string]any) (map[string]any, error) {
	s.t.Helper()
	list := []any{}
	for _, a := range actions {
		list = append(list, a)
	}
	args := map[string]any{"contract": 2.0, "actions": list}
	if observe != nil {
		args["observe"] = map[string]any{"mode": observe}
	}
	return s.useArgs(ctx, args)
}

func (s *portalStage) useArgs(ctx context.Context, args map[string]any) (map[string]any, error) {
	result, err := s.v.guard(func(context.Context, map[string]any) (any, error) {
		s.t.Error("the way of other systems")
		return nil, nil
	}, "desktop.use", true)(ctx, args)
	if err != nil {
		return nil, err
	}
	return result.(map[string]any)["structuredContent"].(map[string]any), nil
}

// look is what an AI does first.
func (s *portalStage) look(ctx context.Context) {
	s.t.Helper()
	if state, err := s.use(ctx, "full", map[string]any{"type": "observe", "mode": "none"}); err != nil || state["status"] != "ready" || state["image_width"] == nil {
		s.t.Fatalf("%v %v", state, err)
	}
	s.events()
}

func (s *portalStage) code(want string, state map[string]any, err error) {
	s.t.Helper()
	if err != nil || state["code"] != want {
		s.t.Fatalf("%v (%v), want %s", state, err, want)
	}
}

func (s *portalStage) silent() {
	s.t.Helper()
	if sent := s.events(); slices.ContainsFunc(sent, func(e string) bool { return !strings.HasPrefix(e, "through") }) {
		s.t.Fatalf("sent %q", sent)
	}
}

const portalBoth = computer.InputPointer | computer.InputKeyboard

func portalType(text string) map[string]any { return map[string]any{"type": "type", "text": text} }
func portalKey(keys string) map[string]any  { return map[string]any{"type": "key", "keys": keys} }
func portalClick(x, y float64) map[string]any {
	return map[string]any{"type": "click", "x": x, "y": y}
}

// viewOnly presses "See the screen only" on the first card.
func (s *portalStage) viewOnly() {
	s.t.Helper()
	before := s.dialogs
	if !s.card.SelectLocal(1) {
		s.t.Fatal("the choice did not count")
	}
	s.until("the dialog for pictures", func() bool { return s.dialogs == before+1 && s.aside })
}

func TestPortalUseAsksForEachPermissionApart(t *testing.T) {
	s := newPortalStage(t)
	click := portalClick(400, 300)
	_, err := s.use(s.ctx, nil, click)
	s.wants(err, "SCREEN_PERMISSION_PENDING")
	s.viewOnly()
	s.answer <- dialogAnswer{remember: true}
	s.permissionStage.idle()

	// Pictures are allowed now, and nothing else. The AI does not ask at once for
	// what the person has just left out.
	_, err = s.use(s.ctx, nil, click)
	s.wants(err, "INPUT_PERMISSION_DECLINED")
	s.wants(err, "allowed pictures only")
	s.v.permission.mu.Lock()
	s.v.permission.kind[permitInput].last = permissionEnd{}
	s.v.permission.mu.Unlock()
	_, err = s.use(s.ctx, nil, click)
	s.wants(err, "INPUT_PERMISSION_PENDING")
	if len(s.asked) != 1 || s.asked[0] != "screen" {
		t.Fatalf("dialogs %q", s.asked)
	}
	_, err = s.use(s.ctx, "full", map[string]any{"type": "observe", "mode": "none"})
	if err == nil {
		t.Fatal("a picture with the question on the screen")
	}
	s.card.SelectLocal(2)
	s.permissionStage.idle()
	_, err = s.use(s.ctx, nil, click)
	s.wants(err, "INPUT_PERMISSION_DECLINED")
	s.look(s.ctx) // still allowed
	if state := s.v.inputPermissionStatus(s.ctx); state["state"] != "not_granted" {
		t.Fatalf("%v", state)
	}
	s.silent()

	// The person changes their mind; the AI waited.
	s.v.permission.mu.Lock()
	s.v.permission.kind[permitInput].last = permissionEnd{}
	s.v.permission.mu.Unlock()
	_, err = s.use(s.ctx, nil, click)
	s.wants(err, "INPUT_PERMISSION_PENDING")
	s.allow()
	s.answer <- dialogAnswer{remember: true}
	s.permissionStage.idle()
	if s.asked[1] != "input mouse+keyboard" || s.live() != 0 {
		t.Fatalf("dialogs %q, %d sessions without work", s.asked, s.live())
	}
	s.look(s.ctx)
	state, err := s.use(s.ctx, nil, click)
	if err != nil || state["status"] != "ready" {
		t.Fatalf("%v %v", state, err)
	}
	want := []string{"through true", "move 400,300", "left true", "left false", "through false"}
	if got := s.events(); !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	if status := s.v.inputPermissionStatus(s.ctx); status["state"] != "granted" || len(status["devices"].([]string)) != 2 {
		t.Fatalf("%v", status)
	}
}

// GNOME leaves "Allow Remote Interaction" off. A person who missed it gets the
// dialog again if they want, without a new request of the AI.
func TestPortalUseSwitchInTheDialogWasOff(t *testing.T) {
	begin := func() *portalStage {
		s := newPortalStage(t)
		s.grant(0)
		s.look(s.ctx)
		_, err := s.use(s.ctx, nil, portalClick(400, 300))
		s.wants(err, "INPUT_PERMISSION_PENDING")
		s.card.SelectLocal(1) // mouse only
		s.until("the system dialog", func() bool { return s.dialogs == 1 })
		s.answer <- dialogAnswer{err: fmt.Errorf("%w: %w", computer.ErrUnavailable, computer.ErrInteractionOff)}
		s.until("the card about the switch", func() bool { return len(s.cards) == 3 && !s.aside })
		return s
	}
	s := begin()
	_, err := s.use(s.ctx, nil, portalClick(400, 300))
	s.wants(err, "INPUT_PERMISSION_PENDING")
	s.allow()
	s.answer <- dialogAnswer{remember: true}
	s.permissionStage.idle()
	if !slices.Equal(s.asked, []string{"input mouse", "input mouse"}) {
		t.Fatalf("%q", s.asked)
	}
	s.look(s.ctx)
	if state, err := s.use(s.ctx, nil, portalClick(400, 300)); err != nil || state["status"] != "ready" {
		t.Fatalf("%v %v", state, err)
	}

	s = begin()
	s.card.SelectLocal(1)
	s.permissionStage.idle()
	_, err = s.use(s.ctx, nil, portalClick(400, 300))
	s.wants(err, "chose Not now")
	s.silent()

	// Not for ever.
	s = begin()
	for range permissionRetries {
		s.allow()
		s.answer <- dialogAnswer{err: fmt.Errorf("%w: %w", computer.ErrUnavailable, computer.ErrInteractionOff)}
		s.until("an end or the next card", func() bool { return !s.aside })
	}
	s.permissionStage.idle()
	_, err = s.use(s.ctx, nil, portalClick(400, 300))
	s.wants(err, "left Allow Remote Interaction off")
	if s.dialogs != 1+permissionRetries {
		t.Fatalf("%d dialogs", s.dialogs)
	}
	s.silent()

	// Stop on that card stops everything.
	s = begin()
	s.lease.press()
	s.permissionStage.idle()
	if s.stops.Load() != 1 {
		t.Fatalf("%d stops", s.stops.Load())
	}
}

func TestPortalUseMouseAlone(t *testing.T) {
	s := newPortalStage(t)
	s.grant(0)
	s.look(s.ctx)
	_, err := s.use(s.ctx, nil, portalClick(400, 300))
	s.wants(err, "INPUT_PERMISSION_PENDING")
	s.card.SelectLocal(1)
	s.until("the system dialog", func() bool { return s.dialogs == 1 })
	s.answer <- dialogAnswer{remember: true}
	s.permissionStage.idle()
	if s.asked[0] != "input mouse" {
		t.Fatalf("%q", s.asked)
	}
	s.look(s.ctx)
	// Nothing of a batch goes out if a part of it is not allowed.
	for _, batch := range [][]map[string]any{{portalType("a")}, {portalClick(400, 300), portalKey("enter")}, {{"type": "click", "x": 400.0, "y": 300.0, "modifiers": []any{"ctrl"}}}} {
		_, err = s.use(s.ctx, nil, batch...)
		s.wants(err, "INPUT_PERMISSION_PARTIAL")
	}
	s.silent()
	if state, err := s.use(s.ctx, nil, portalClick(400, 300)); err != nil || state["status"] != "ready" {
		t.Fatalf("%v %v", state, err)
	}
	if s.dialogs != 1 {
		t.Fatal("asked again for what the person left out")
	}
}

func TestPortalUseRefusesBeforeAnything(t *testing.T) {
	s := newPortalStage(t) // no permission at all
	for name, tc := range map[string]struct {
		action map[string]any
		args   map[string]any
		want   string
	}{
		"a list of windows": {map[string]any{"type": "list_windows"}, nil, "does not tell programs which windows"},
		"bring forward":     {map[string]any{"type": "activate", "app": "x"}, nil, "bring a window forward"},
		"press by words":    {map[string]any{"type": "press", "text": "OK"}, nil, "click X Y"},
		"click by words":    {map[string]any{"type": "click", "text": "OK"}, nil, "click X Y"},
		"Super":             {portalKey("super"), nil, ""},
		"Super+L":           {portalKey("super+l"), nil, "SYSTEM_SHORTCUT"},
		"Alt+Tab":           {portalKey("alt+tab"), nil, "SYSTEM_SHORTCUT"},
		"Alt+F2":            {portalKey("alt+f2"), nil, "SYSTEM_SHORTCUT"},
		"Alt+F4":            {portalKey("alt+f4"), nil, "SYSTEM_SHORTCUT"},
		"Ctrl+Alt+Delete":   {portalKey("ctrl+alt+delete"), nil, ""},
		"Ctrl+Alt+T":        {portalKey("ctrl+alt+t"), nil, "SYSTEM_SHORTCUT"},
		"Dotway itself":     {map[string]any{"type": "open", "app": "Dotway"}, nil, "does not open itself"},
		"expected window":   {portalClick(400, 300), map[string]any{"expected_scope": strings.Repeat("a", 32)}, "which window is in front"},
		"old contract":      {portalClick(400, 300), map[string]any{"contract": 1.0}, "contract 2 only"},
	} {
		args := map[string]any{"contract": 2.0, "actions": []any{portalClick(400, 300), tc.action}}
		for key, value := range tc.args {
			args[key] = value
		}
		if _, err := s.useArgs(s.ctx, args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if s.permissionPending() || s.pictures != 0 {
		t.Fatal("the person was asked for something that cannot be done")
	}
	s.silent()
}

func (s *portalStage) permissionPending() bool { return s.v.permissionPending() }

func TestPortalUseChecksThePlace(t *testing.T) {
	s := newPortalStage(t)
	s.grant(portalBoth)
	click := portalClick(400, 300)
	at := image.Pt(400, 300).Sub(portalDisplay.Min)
	state, err := s.use(s.ctx, nil, click)
	s.code("STALE_FRAME", state, err)
	if state["image_width"] == nil {
		t.Fatal("no picture to go on with")
	}
	s.silent()
	// The picture that came back counts.
	if state, err = s.use(s.ctx, nil, click); err != nil || state["status"] != "ready" {
		t.Fatalf("%v %v", state, err)
	}
	s.events()

	// Something else is there now.
	s.paint(image.Rect(at.X-60, at.Y-30, at.X+60, at.Y+30), 250)
	state, err = s.use(s.ctx, nil, click)
	s.code("STALE_FRAME", state, err)
	s.silent()
	// A change far away does not matter.
	s.paint(image.Rect(0, 0, 60, 60), 0)
	if state, err = s.use(s.ctx, nil, click); err != nil || state["status"] != "ready" {
		t.Fatalf("%v %v", state, err)
	}
	s.events()
	// Another page does, even if this place looks the same.
	s.paint(image.Rect(0, 0, portalDisplay.Dx(), at.Y-30), 90)
	s.paint(image.Rect(0, at.Y+30, portalDisplay.Dx(), portalDisplay.Dy()), 90)
	state, err = s.use(s.ctx, nil, click)
	s.code("STALE_FRAME", state, err)
	s.silent()

	state, err = s.use(s.ctx, nil, portalClick(100, 300))
	s.code("TARGET_OUTSIDE_WINDOW", state, err)
	s.silent()
	// What another user of the device saw says nothing.
	other := s.as("other", "two")
	if _, err = s.use(other, nil, click); err == nil {
		t.Fatal("the permission of another user was used")
	}
	s.silent()
}

func TestPortalUseKeysGoWhereTheAIClicked(t *testing.T) {
	s := newPortalStage(t)
	s.grant(portalBoth)
	s.look(s.ctx)
	state, err := s.use(s.ctx, nil, portalType("abc"))
	s.code("FOCUS_UNKNOWN", state, err)
	s.silent()
	if state, err = s.use(s.ctx, nil, portalClick(400, 300), portalType("abc")); err != nil || state["status"] != "ready" {
		t.Fatalf("%v %v", state, err)
	}
	if got := s.events(); !slices.Contains(got, "type abc") {
		t.Fatalf("%q", got)
	}
	if state, err = s.use(s.ctx, nil, portalKey("ctrl+s")); err != nil || state["status"] != "ready" {
		t.Fatalf("%v %v", state, err)
	}
	if got := s.events(); !slices.Equal(got, []string{"key ctrl+s"}) {
		t.Fatalf("%q", got)
	}
	// A new badge has the keyboard now, or a new program.
	s.v.revokePresentation()
	state, err = s.use(s.ctx, nil, portalKey("enter"))
	s.code("FOCUS_UNKNOWN", state, err)
	s.silent()
	if state, err = s.use(s.ctx, nil, portalClick(400, 300), map[string]any{"type": "open", "app": "Text Editor"}, portalType("no")); err != nil {
		t.Fatal(err)
	}
	s.code("FOCUS_UNKNOWN", state, nil)
	if got := s.events(); slices.Contains(got, "type no") || !slices.Contains(got, "launch") {
		t.Fatalf("%q", got)
	}
}

// A badge above all windows leaves the keyboard where it is, so the AI may go on
// without another click. Once it is an ordinary window it may not.
func TestPortalUseKeysUnderABadgeOnTop(t *testing.T) {
	s := newPortalStage(t)
	s.onTop = true
	s.grant(portalBoth)
	s.look(s.ctx)
	state, err := s.use(s.ctx, nil, portalType("abc"))
	s.code("FOCUS_UNKNOWN", state, err)
	ready := func(actions ...map[string]any) {
		t.Helper()
		if state, err := s.use(s.ctx, nil, actions...); err != nil || state["status"] != "ready" {
			t.Fatalf("%v %v", state, err)
		}
	}
	ready(portalClick(400, 300), portalType("abc"))
	s.v.revokePresentation()
	ready(portalKey("ctrl+s"))
	ready(portalKey("ctrl+s"))
	s.v.standby.mu.Lock()
	s.v.standby.idle.display.(*portalSignLease).ordinary = true
	s.v.standby.mu.Unlock()
	state, err = s.use(s.ctx, nil, portalKey("enter"))
	s.code("FOCUS_UNKNOWN", state, err)
	ready(portalClick(400, 300), portalKey("enter"))
	ready(portalKey("enter")) // the same window counts once
}

func TestPortalUseLeavesThePersonAlone(t *testing.T) {
	s := newPortalStage(t)
	s.grant(portalBoth)
	s.look(s.ctx)
	s.idle = func() time.Duration { return 100 * time.Millisecond }
	state, err := s.use(s.ctx, nil, portalClick(400, 300))
	s.code("PERSON_ACTIVE", state, err)
	s.silent()
	if state["retryable"] != true {
		t.Fatalf("%v", state)
	}

	// The person takes the mouse while the AI waits between two steps.
	s.idle = func() time.Duration { return time.Hour }
	s.before = func(event string) {
		if event == "left false" {
			took := time.Now().Add(500 * time.Millisecond)
			s.idle = func() time.Duration { return max(0, time.Since(took)) }
		}
	}
	first := portalClick(400, 300)
	first["settle"] = map[string]any{"min_ms": 900.0}
	state, err = s.use(s.ctx, nil, first, portalType("no"))
	if err != nil || state["status"] != "stopped" || state["code"] != "PERSON_ACTIVE" || state["completed"] != 1 {
		t.Fatalf("%v %v", state, err)
	}
	if got := s.events(); slices.Contains(got, "type no") || !slices.Contains(got, "left true") {
		t.Fatalf("%q", got)
	}
	if s.live() != 0 {
		t.Fatal("the session stays open")
	}
}

// Whatever ends a drag, the button is let go.
func TestPortalUseLetsGo(t *testing.T) {
	s := newPortalStage(t)
	s.grant(portalBoth)
	s.look(s.ctx)
	drag := map[string]any{"type": "drag", "from": []any{300.0, 200.0}, "to": []any{700.0, 400.0}, "steps": 30.0}
	if state, err := s.use(s.ctx, nil, drag); err != nil || state["status"] != "ready" {
		t.Fatalf("%v %v", state, err)
	}
	got := s.events()
	if got[1] != "move 300,200" || got[2] != "left true" || got[len(got)-2] != "left false" || !slices.Contains(got, "move 700,400") {
		t.Fatalf("%q", got)
	}
	moves := 0
	s.before = func(event string) {
		if strings.HasPrefix(event, "move") {
			if moves++; moves == 5 {
				s.blocked.Store(true)
			}
		}
	}
	pictures := s.pictures
	state, err := s.use(s.ctx, nil, drag)
	if err != nil || state["status"] != "stopped" || state["code"] != "COMPUTER_USE_DISABLED" || state["image_width"] != nil || s.pictures != pictures+1 {
		t.Fatalf("%v %v, %d pictures", state, err, s.pictures-pictures)
	}
	got = s.events()
	if down, up := slices.Index(got, "left true"), slices.Index(got, "left false"); down < 0 || up < down || slices.Contains(got, "move 700,400") {
		t.Fatalf("%q", got)
	}
}

func TestPortalUseGuardedWindows(t *testing.T) {
	s := newPortalStage(t)
	s.grant(portalBoth)
	s.look(s.ctx)
	s.windows = computer.ToldWindows{{App: "x"}, {App: "portal", Guarded: "a dialog that gives permissions is open"}}
	state, err := s.use(s.ctx, nil, portalClick(400, 300))
	s.code("PROTECTED_WINDOW_OPEN", state, err)
	s.silent()
	s.windows, s.told = nil, errors.New("no answer")
	if state, err = s.use(s.ctx, nil, portalClick(400, 300)); err != nil || state["status"] != "blocked" {
		t.Fatalf("%v %v", state, err)
	}
	s.silent()
	if s.live() != 0 {
		t.Fatal("a session was opened")
	}
}

func TestPortalUseKeepsOneSession(t *testing.T) {
	granted := func(t *testing.T) *portalStage {
		s := newPortalStage(t)
		s.grant(portalBoth)
		s.look(s.ctx)
		for range 2 {
			if state, err := s.use(s.ctx, nil, portalClick(400, 300)); err != nil || state["status"] != "ready" {
				t.Fatalf("%v %v", state, err)
			}
		}
		if len(s.sessions) != 1 || s.live() != 1 {
			t.Fatalf("%d sessions, %d live", len(s.sessions), s.live())
		}
		return s
	}
	remembered := func(s *portalStage) int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.grants) }

	t.Run("Stop of the top bar takes the permission back", func(t *testing.T) {
		s := granted(t)
		close(s.sessions[0].ended)
		s.until("forgotten", func() bool { return len(s.grants) == 0 })
		s.until("told", func() bool { return true })
		time.Sleep(20 * time.Millisecond)
		_, err := s.use(s.ctx, nil, portalClick(400, 300))
		s.wants(err, "stopped the control in the top bar")
		s.look(s.ctx) // pictures have a permission of their own
	})
	t.Run("a lock keeps the permission", func(t *testing.T) {
		s := granted(t)
		s.events()
		s.locked.Store(true)
		close(s.sessions[0].ended)
		time.Sleep(50 * time.Millisecond)
		if _, err := s.use(s.ctx, nil, portalClick(400, 300)); !errors.Is(err, computer.ErrProtectedSurface) || remembered(s) != 1 {
			t.Fatalf("%v, %d remembered", err, remembered(s))
		}
		s.silent()
		s.locked.Store(false)
		if state, err := s.use(s.ctx, nil, portalClick(400, 300)); err != nil || state["status"] != "ready" || s.dialogs != 0 {
			t.Fatalf("after unlocking: %v %v", state, err)
		}
	})
	t.Run("the owner turns Computer Use off", func(t *testing.T) {
		s := granted(t)
		s.events()
		s.blocked.Store(true)
		_, err := s.use(s.ctx, nil, portalClick(400, 300))
		s.wants(err, "Computer Use is off")
		s.until("nothing left", func() bool { return len(s.grants) == 0 && len(s.screens) == 0 && s.live() == 0 })
		s.silent()
	})
	t.Run("a question on the badge ends it", func(t *testing.T) {
		s := granted(t)
		s.v.permission.mu.Lock()
		_, err := s.v.beginPermissionLocked(s.ctx, permitWindow, computer.ScreenShareOwner{Window: true}, false, "ai")
		s.v.permission.mu.Unlock()
		if err != nil || s.live() != 0 {
			t.Fatalf("%v, %d live", err, s.live())
		}
	})
	t.Run("GNOME no longer knows it", func(t *testing.T) {
		s := granted(t)
		s.v.releaseInput()
		s.events()
		s.refused = true
		_, err := s.use(s.ctx, nil, portalClick(400, 300))
		s.wants(err, "INPUT_PERMISSION_PENDING")
		s.silent()
	})
}

// The portal was started again meanwhile: the waiting session is of no use, and
// must not be kept for the next batch.
func TestPortalUseOpensAnewAfterARefusal(t *testing.T) {
	s := newPortalStage(t)
	s.grant(computer.InputPointer | computer.InputKeyboard)
	s.look(s.ctx)
	if _, err := s.use(s.ctx, nil, portalClick(400, 300)); err != nil {
		t.Fatal(err)
	}
	if s.live() != 1 {
		t.Fatalf("%d sessions wait", s.live())
	}
	s.mu.Lock()
	s.fail = fmt.Errorf("%w: %w: the portal refused the input", computer.ErrInputNotSent, computer.ErrUnavailable)
	s.mu.Unlock()
	s.look(s.ctx)
	if state, err := s.use(s.ctx, nil, portalClick(400, 300)); err == nil && state["status"] == "ready" {
		t.Fatalf("%v", state)
	}
	if s.live() != 0 {
		t.Fatal("a session that the portal refuses waits for the next batch")
	}
	s.mu.Lock()
	s.fail = nil
	s.mu.Unlock()
	s.look(s.ctx)
	if state, err := s.use(s.ctx, nil, portalClick(400, 300)); err != nil || state["status"] != "ready" {
		t.Fatalf("%v %v", state, err)
	}
}

func TestPortalUseNotRemembered(t *testing.T) {
	s := newPortalStage(t)
	s.grant(0)
	s.look(s.ctx)
	_, err := s.use(s.ctx, nil, portalClick(400, 300))
	s.wants(err, "INPUT_PERMISSION_PENDING")
	s.allow()
	s.answer <- dialogAnswer{}
	s.permissionStage.idle()
	if state, err := s.use(s.ctx, nil, portalClick(400, 300)); err != nil || state["status"] != "ready" {
		t.Fatalf("%v %v", state, err)
	}
	if s.live() != 0 || s.open != 0 {
		t.Fatalf("%d sessions, %d consents are still open", s.live(), s.open)
	}
	s.events()
	_, err = s.use(s.ctx, nil, portalClick(400, 300))
	s.wants(err, "INPUT_PERMISSION_PENDING")
	s.silent()
}

func TestPortalUseStopsInTheMiddle(t *testing.T) {
	s := newPortalStage(t)
	s.grant(portalBoth)
	s.look(s.ctx)
	s.before = func(event string) {
		if event == "type one" {
			s.blocked.Store(true) // Stop, or the owner's switch
		}
	}
	state, err := s.use(s.ctx, nil, portalClick(400, 300), portalType("one"), portalType("two"), portalClick(400, 300))
	if err == nil && state["status"] != "stopped" {
		t.Fatalf("%v %v", state, err)
	}
	if got := s.events(); slices.Contains(got, "type two") {
		t.Fatalf("%q", got)
	}
	s.until("the session is closed", func() bool { return s.live() == 0 })
}

func TestPortalUseNoPictureAfterComputerUseWentOff(t *testing.T) {
	s := newPortalStage(t)
	s.grant(portalBoth)
	s.look(s.ctx)
	pictures := s.pictures
	s.before = func(event string) {
		if event == "left false" {
			s.blocked.Store(true)
		}
	}
	state, err := s.use(s.ctx, "full", portalClick(400, 300))
	if err != nil || state["status"] != "stopped" || state["image_width"] != nil || s.pictures != pictures+1 {
		t.Fatalf("%v %v, %d pictures", state, err, s.pictures-pictures)
	}
	if s.live() != 0 {
		t.Fatal("the session stays open")
	}
}

func TestPortalUseOneWindowHasItsOwnPermission(t *testing.T) {
	s := newPortalStage(t)
	s.grant(portalBoth)
	window := map[string]any{"type": "observe", "mode": "window"}
	_, err := s.use(s.ctx, nil, window)
	s.wants(err, "WINDOW_PERMISSION_PENDING")
	s.allow()
	s.answer <- dialogAnswer{remember: true}
	s.permissionStage.idle()
	if s.asked[0] != "window" {
		t.Fatalf("%q", s.asked)
	}
	state, err := s.use(s.ctx, nil, window)
	if err != nil || state["status"] != "ready" || state["coordinate_space"] != nil {
		t.Fatalf("%v %v", state, err)
	}
	// It is no picture to click by.
	state, err = s.use(s.ctx, nil, portalClick(400, 300))
	s.code("STALE_FRAME", state, err)
	s.silent()
	// And the other way round: a window is no display.
	s.mu.Lock()
	for owner := range s.screens {
		if !owner.Window {
			delete(s.screens, owner)
		}
	}
	s.mu.Unlock()
	_, err = s.use(s.ctx, "full", map[string]any{"type": "observe", "mode": "none"})
	s.wants(err, "SCREEN_PERMISSION_PENDING")
}

func TestPortalSamePlace(t *testing.T) {
	page := func(marks ...image.Rectangle) *image.Gray {
		g := image.NewGray(image.Rect(0, 0, 200, 100))
		for i := range g.Pix {
			g.Pix[i] = 230
		}
		for _, r := range marks {
			for y := r.Min.Y; y < r.Max.Y; y++ {
				for x := r.Min.X; x < r.Max.X; x++ {
					g.SetGray(x, y, color.Gray{Y: 40})
				}
			}
		}
		return g
	}
	shaded := func(g *image.Gray, by int) *image.Gray {
		out := image.NewGray(g.Rect)
		for i, p := range g.Pix {
			out.Pix[i] = uint8(max(0, int(p)-by))
		}
		return out
	}
	word, caret := image.Rect(70, 40, 130, 52), image.Rect(135, 40, 136, 56)
	at := image.Pt(100, 50)
	for name, tc := range map[string]struct {
		before, now *image.Gray
		same        bool
	}{
		"the same":                 {page(word), page(word), true},
		"a caret":                  {page(word), page(word, caret), true},
		"a button under the mouse": {page(word), shaded(page(word), 25), true},
		"another word":             {page(word), page(image.Rect(64, 56, 120, 66)), false},
		"words on an empty place":  {page(), page(word), false},
		"the word is gone":         {page(word), page(), false},
		"a dark dialog in front":   {page(word), shaded(page(word), 120), false},
		"both empty":               {page(), page(), true},
	} {
		if got := samePlace(tc.before, tc.now, at); got != tc.same {
			t.Errorf("%s: %v", name, got)
		}
	}
	if samePlace(page(), page(), image.Pt(900, 900)) {
		t.Error("a place outside of the picture")
	}
}

// Settings and the command line ask and take back for each permission apart.
func TestPortalInputFromSettings(t *testing.T) {
	s := newPortalStage(t)
	s.v.desk = &ScreenPermissionDesk{StateDir: t.TempDir(), Device: "device", Owner: ownerBinding("owner", "device")}
	s.ctx = s.as("owner", "one")
	ids := func() (list []string) {
		for _, item := range s.v.permissionItems(t.Context()) {
			list = append(list, fmt.Sprint(item.ID, " ", item.Granted, " ", strings.Join(item.Devices, "+"), item.Clipboard))
		}
		return list
	}
	s.grant(computer.InputPointer)
	if got := ids(); !slices.Equal(got, []string{"screen_recording true false", "remote_input true mousetrue"}) {
		t.Fatalf("%q", got)
	}
	// Mouse alone is something to ask about again; a refusal leaves it as it was.
	if code := s.v.askByPerson(t.Context(), permitInput, "person"); code != "" {
		t.Fatal(code)
	}
	s.card.SelectLocal(2)
	s.permissionStage.idle()
	if got := ids(); got[1] != "remote_input true mousetrue" {
		t.Fatalf("%q", got)
	}
	if code := s.v.askByPerson(t.Context(), permitInput, "person"); code != "" {
		t.Fatal(code) // the person need not wait after their own refusal
	}
	s.allow()
	s.answer <- dialogAnswer{remember: true}
	s.permissionStage.idle()
	if got := ids(); got[1] != "remote_input true mouse+keyboardtrue" {
		t.Fatalf("%q", got)
	}
	if code := s.v.askByPerson(t.Context(), permitInput, "person"); code != permissionAlready {
		t.Fatal(code)
	}
	s.v.forgetByPerson(t.Context(), permitInput)
	if got := ids(); !slices.Equal(got, []string{"screen_recording true false", "remote_input false false"}) {
		t.Fatalf("%q", got)
	}
	s.look(s.ctx)
	_, err := s.use(s.ctx, nil, portalClick(400, 300))
	s.wants(err, "INPUT_PERMISSION_PENDING")
	s.silent()
}
