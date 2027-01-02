package tools

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

// permissionStage is a device where the system asks which screen may be seen.
// Person and system dialog are played by the test.
type permissionStage struct {
	leftovers atomic.Int32
	t         *testing.T
	v         *visionRuntime
	ctx       context.Context

	session  chan struct{}
	blocked  atomic.Bool
	locked   atomic.Bool
	stops    atomic.Int32
	revision atomic.Int64

	mu       sync.Mutex
	cards    []string
	card     *computer.PromptDecision
	aside    bool
	lease    *permissionLease
	stored   *computer.ScreenShareOwner
	refuse   bool // the desktop no longer accepts what is stored
	dialogs  int
	answer   chan dialogAnswer
	open     int // consents that were not closed
	pictures int
}

type dialogAnswer struct {
	remember bool
	off      bool // Share with Allow Remote Interaction off
	err      error
}

type permissionLease struct {
	s        *permissionStage
	stop     chan struct{}
	stopOnce sync.Once
	closed   atomic.Bool
}

func (l *permissionLease) Stopped() <-chan struct{} { return l.stop }
func (l *permissionLease) Close() error             { l.closed.Store(true); return nil }
func (l *permissionLease) press()                   { l.stopOnce.Do(func() { close(l.stop) }) }
func (l *permissionLease) ShowCard(_ context.Context, card *computer.PromptDecision, aside bool) error {
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	if _, answered := l.s.card.Result(); !answered {
		return computer.ErrUnavailable // like the real badge: no open card is replaced
	}
	l.s.card, l.s.aside = card, aside
	l.s.cards = append(l.s.cards, "next")
	return nil
}

func (s *permissionStage) BeginControl(_ context.Context, r computer.ControlIndicatorRequest) (computer.ControlLease, error) {
	if r.Prompt == nil {
		return &goldenLease{stop: make(chan struct{})}, nil
	}
	if r.Mode != computer.ControlStandby {
		s.t.Errorf("the badge claims %q before any permission", r.Mode)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lease, s.card, s.cards = &permissionLease{s: s, stop: make(chan struct{})}, r.Prompt, []string{"first"}
	return s.lease, nil
}

type permissionBackend struct {
	goldenBackend
	s *permissionStage
}

func (b permissionBackend) CheckCaptureSession(context.Context) error {
	if b.s.locked.Load() {
		return computer.ErrProtectedSurface
	}
	return nil
}

func (s *permissionStage) ScreenShareRoute(ctx context.Context) bool {
	return computer.PortalDisplayObservation(ctx)
}

func (s *permissionStage) RememberedScreenShare(o computer.ScreenShareOwner) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Unix(1, 0), s.stored != nil && *s.stored == o
}

func (s *permissionStage) ForgetScreenShare(context.Context, computer.ScreenShareOwner) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stored = nil
	return nil
}

func (s *permissionStage) ForgetLeftovers(context.Context, string) int {
	s.leftovers.Add(1)
	if s.v.permissionPending() {
		s.t.Error("a session of GNOME while the person is asked")
	}
	return 0
}

func (s *permissionStage) AskScreenShare(ctx context.Context, o computer.ScreenShareOwner) (computer.HeldScreenShare, error) {
	s.mu.Lock()
	s.dialogs++
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case a := <-s.answer:
		if a.err != nil {
			return nil, a.err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if a.remember {
			s.stored = &o
		}
		s.open++
		return &permissionHeld{s: s, remember: a.remember}, nil
	}
}

type permissionHeld struct {
	s        *permissionStage
	remember bool
	once     sync.Once
}

func (h *permissionHeld) Remembered() bool { return h.remember }
func (h *permissionHeld) Close() error {
	h.once.Do(func() { h.s.mu.Lock(); h.s.open--; h.s.mu.Unlock() })
	return nil
}

func newPermissionStage(t *testing.T) *permissionStage {
	s := &permissionStage{t: t, session: make(chan struct{}), answer: make(chan dialogAnswer, 1)}
	s.v = &visionRuntime{
		backend: permissionBackend{s: s}, indicator: s, shares: s, blocked: s.blocked.Load,
		localStop: func() { s.stops.Add(1); s.blocked.Store(true); s.revision.Add(1) }, stateRevision: s.revision.Load,
	}
	s.v.calls = make(chan struct{}, 1)
	s.v.watches = map[desktopActor]*desktopWatch{}
	s.ctx = s.as("owner", "one")
	wait, result := permissionCallWait, permissionResultTime
	permissionCallWait, permissionResultTime = 150*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { permissionCallWait, permissionResultTime = wait, result })
	return s
}

func (s *permissionStage) as(actor, session string) context.Context {
	return engine.WithExecutionMeta(s.t.Context(), engine.ExecutionMeta{Actor: actor, DeviceID: "device", SessionID: session, ComputerUse: true, SessionDone: s.session})
}

func (s *permissionStage) capture(ctx context.Context) error {
	_, err := s.v.guard(func(context.Context, map[string]any) (any, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.refuse {
			s.refuse, s.stored = false, nil
			return nil, computer.ErrScreenShareAgain
		}
		s.pictures++
		return map[string]any{}, nil
	}, "screen.capture", true)(ctx, nil)
	return err
}

func (s *permissionStage) wants(err error, text string) {
	s.t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		s.t.Fatalf("err=%v, want %s", err, text)
	}
}

func (s *permissionStage) until(what string, met func() bool) {
	s.t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		s.mu.Lock()
		ok := met()
		s.mu.Unlock()
		if ok {
			return
		}
	}
	s.t.Fatal("never: " + what)
}

// allow presses Allow on the badge and waits for the system's dialog.
func (s *permissionStage) allow() {
	s.t.Helper()
	s.mu.Lock()
	card, before := s.card, s.dialogs
	s.mu.Unlock()
	if !card.SelectLocal(0) {
		s.t.Fatal("Allow did not count")
	}
	s.until("the system dialog", func() bool { return s.dialogs == before+1 && s.aside })
}

func (s *permissionStage) idle() {
	s.t.Helper()
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		s.v.permission.mu.Lock()
		over := s.v.permission.flow == nil
		s.v.permission.mu.Unlock()
		if over {
			return
		}
		if time.Now().After(end) {
			s.t.Fatal("the request did not end")
		}
	}
}

func TestScreenPermissionOnceForManyPictures(t *testing.T) {
	s := newPermissionStage(t)
	s.wants(s.capture(s.ctx), "SCREEN_PERMISSION_PENDING")
	if s.pictures != 0 || s.dialogs != 0 {
		t.Fatal("a picture or a dialog before the person pressed Allow")
	}
	// Meanwhile no other desktop tool works, and no second request appears.
	_, err := s.v.guard(func(context.Context, map[string]any) (any, error) { t.Error("ran"); return nil, nil }, "desktop.click", true)(s.ctx, map[string]any{"x": 1, "y": 1})
	s.wants(err, "SCREEN_PERMISSION_PENDING")
	s.wants(s.capture(s.as("other", "two")), "SCREEN_PERMISSION_PENDING")

	s.allow()
	s.wants(s.capture(s.ctx), "SCREEN_PERMISSION_PENDING: the person at this device is being asked (waiting_in_the_system_dialog)")
	if state := s.v.screenPermissionStatus(s.ctx); state["state"] != "waiting_in_the_system_dialog" || state["remembered"] != false {
		t.Fatalf("an open dialog is reported as %v", state)
	}
	s.answer <- dialogAnswer{remember: true}
	for i := range 10 {
		if err := s.capture(s.ctx); err != nil {
			t.Fatalf("picture %d: %v", i+1, err)
		}
	}
	if s.pictures != 10 || s.dialogs != 1 || s.open != 0 || !s.lease.closed.Load() {
		t.Fatalf("pictures=%d dialogs=%d open=%d", s.pictures, s.dialogs, s.open)
	}
	if state := s.v.screenPermissionStatus(s.ctx); state["state"] != "granted" || state["remembered"] != true {
		t.Fatalf("%v", state)
	}
}

func TestScreenPermissionNotRememberedAsksAgain(t *testing.T) {
	s := newPermissionStage(t)
	s.wants(s.capture(s.ctx), "PENDING")
	s.allow()
	s.answer <- dialogAnswer{}
	if err := s.capture(s.ctx); err != nil {
		t.Fatal(err)
	}
	s.idle()
	s.wants(s.capture(s.ctx), "PENDING")
	if s.pictures != 1 || s.open != 0 || len(s.cards) != 1 {
		t.Fatalf("pictures=%d open=%d cards=%v", s.pictures, s.open, s.cards)
	}
}

func TestScreenPermissionRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func(*permissionStage)
		want string
	}{
		{"Not now", func(s *permissionStage) { s.card.SelectLocal(1) }, "DECLINED: the person at this device chose Not now"},
		{"X on the badge", func(s *permissionStage) { s.card.DeclineLocal() }, "DECLINED: the person at this device closed the badge."},
		{"Cancel in the dialog", func(s *permissionStage) { s.allow(); s.answer <- dialogAnswer{err: computer.ErrConsentRequired} }, "DECLINED: the person at this device cancelled the dialog of the desktop"},
		{"X while the dialog is open", func(s *permissionStage) { s.allow(); s.card.DeclineLocal() }, "DECLINED: the person at this device closed the badge while"},
		{"the dialog expires", func(s *permissionStage) { s.allow(); s.answer <- dialogAnswer{err: context.DeadlineExceeded} }, "EXPIRED"},
		{"the dialog breaks", func(s *permissionStage) { s.allow(); s.answer <- dialogAnswer{err: errors.New("portal")} }, "FAILED"},
		{"locked while asking", func(s *permissionStage) { s.locked.Store(true) }, "CANCELLED"},
		{"locked in the dialog", func(s *permissionStage) { s.allow(); s.locked.Store(true) }, "CANCELLED"},
		{"the AI is gone", func(s *permissionStage) { s.allow(); close(s.session) }, "CANCELLED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newPermissionStage(t)
			s.wants(s.capture(s.ctx), "PENDING")
			s.v.permission.mu.Lock()
			flow := s.v.permission.flow
			s.v.permission.mu.Unlock()
			tc.do(s)
			select {
			case <-flow.ended:
			case <-time.After(3 * time.Second):
				t.Fatal("no answer")
			}
			s.idle()
			if err := permissionError(permitScreen, flow.state, flow.err); !strings.Contains(err.Error(), tc.want) || !errors.Is(err, computer.ErrConsentRequired) {
				t.Fatalf("err=%v", err)
			}
			if s.pictures != 0 || s.open != 0 || s.stored != nil || !s.lease.closed.Load() || s.stops.Load() != 0 {
				t.Fatalf("pictures=%d open=%d stored=%v stops=%d", s.pictures, s.open, s.stored, s.stops.Load())
			}
			if strings.HasPrefix(tc.want, "DECLINED") { // no nagging
				s.wants(s.capture(s.ctx), tc.want)
				if !s.lease.closed.Load() {
					t.Fatal("a new badge right after the refusal")
				}
			}
		})
	}
}

func TestScreenPermissionStopAndRevocation(t *testing.T) {
	granted := func(t *testing.T) *permissionStage {
		s := newPermissionStage(t)
		s.wants(s.capture(s.ctx), "PENDING")
		s.allow()
		s.answer <- dialogAnswer{remember: true}
		if err := s.capture(s.ctx); err != nil {
			t.Fatal(err)
		}
		s.idle()
		return s
	}
	t.Run("Stop on the badge", func(t *testing.T) {
		s := newPermissionStage(t)
		s.wants(s.capture(s.ctx), "PENDING")
		s.allow()
		s.lease.press()
		s.idle()
		s.until("nothing left", func() bool { return s.stops.Load() == 1 && s.stored == nil && s.open == 0 })
		s.wants(s.capture(s.ctx), "Computer Use is off")
	})
	t.Run("the owner turns Computer Use off", func(t *testing.T) {
		s := granted(t)
		s.blocked.Store(true)
		s.wants(s.capture(s.ctx), "Computer Use is off")
		s.until("the permission ends with the revocation", func() bool { return s.stored == nil })
	})
	t.Run("off and on without a call in between", func(t *testing.T) {
		s := granted(t)
		s.revision.Add(2)
		s.wants(s.capture(s.ctx), "PENDING")
		if s.pictures != 1 {
			t.Fatal("a permission from before the revocation was used")
		}
	})
	t.Run("locked", func(t *testing.T) {
		s := granted(t)
		s.locked.Store(true)
		if err := s.capture(s.ctx); !errors.Is(err, computer.ErrProtectedSurface) || s.stored == nil {
			t.Fatalf("err=%v stored=%v", err, s.stored)
		}
		s.locked.Store(false)
		if err := s.capture(s.ctx); err != nil || s.dialogs != 1 {
			t.Fatalf("after unlocking: err=%v dialogs=%d", err, s.dialogs)
		}
	})
	t.Run("the desktop no longer accepts it", func(t *testing.T) {
		s := granted(t)
		s.mu.Lock()
		s.refuse = true
		s.mu.Unlock()
		s.wants(s.capture(s.ctx), "PENDING")
		if s.pictures != 1 || s.dialogs != 1 {
			t.Fatal("no new request on the badge first")
		}
	})
	t.Run("another user of the device", func(t *testing.T) {
		s := granted(t)
		s.wants(s.capture(s.as("other", "two")), "PENDING")
	})
}

func TestScreenPermissionUnusedConsentIsClosed(t *testing.T) {
	s := newPermissionStage(t)
	s.wants(s.capture(s.ctx), "PENDING")
	s.allow()
	s.answer <- dialogAnswer{}
	s.idle()
	s.until("held", func() bool { return s.open == 1 })
	s.v.permission.mu.Lock()
	s.v.permission.kind[permitScreen].heldTimer.Reset(time.Millisecond)
	s.v.permission.mu.Unlock()
	s.until("closed", func() bool { return s.open == 0 })
}

func TestScreenPermissionCardsFitAndSayWhatIsTrue(t *testing.T) {
	for _, vietnamese := range []bool{true, false} {
		cards := []computer.BadgePrompt{
			permissionSwitchCard(false, false, true, vietnamese), permissionSwitchCard(false, true, true, vietnamese),
			permissionSwitchCard(false, true, false, vietnamese), permissionSwitchCard(true, false, true, vietnamese),
			permissionCard(permitInput, true, vietnamese),
		}
		for _, state := range []permissionState{permissionGranted, permissionDeclined, permissionExpired, permissionFailed} {
			for _, kind := range []permissionKind{permitScreen, permitInput} {
				cards = append(cards, permissionResult(kind, true, computer.InputPointer|computer.InputKeyboard, state, true, vietnamese),
					permissionResult(kind, true, computer.InputPointer|computer.InputKeyboard, state, false, vietnamese))
			}
		}
		for kind := range permissionKinds {
			for _, devices := range []computer.InputDevices{computer.InputPointer, computer.InputPointer | computer.InputKeyboard} {
				cards = append(cards, permissionCard(kind, false, vietnamese), permissionWaiting(kind, devices, vietnamese))
				for _, state := range []permissionState{permissionGranted, permissionDeclined, permissionExpired, permissionFailed} {
					cards = append(cards, permissionResult(kind, false, devices, state, true, vietnamese), permissionResult(kind, false, devices, state, false, vietnamese))
				}
			}
		}
		for _, card := range cards {
			if err := card.Validate(); err != nil {
				t.Errorf("%q: %v", card.Question, err)
			}
			if !computer.PromptCardFits(card) {
				t.Errorf("%q does not fit the badge", card.Question)
			}
		}
	}
}
