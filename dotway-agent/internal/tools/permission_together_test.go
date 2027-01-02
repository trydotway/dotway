package tools

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/ospermissions"
)

// Whoever has allowed nothing yet sees one badge and one dialog of GNOME for the
// whole display, the mouse and the keyboard.
func TestOneDialogAllowsPicturesAndInput(t *testing.T) {
	click := portalClick(400, 300)
	for name, first := range map[string]func(*portalStage) error{
		"a click comes first":   func(s *portalStage) error { _, err := s.use(s.ctx, nil, click); return err },
		"a picture comes first": func(s *portalStage) error { return s.capture(s.ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			s := newPortalStage(t)
			s.wants(first(s), "SCREEN_PERMISSION_PENDING")
			if state := s.v.screenPermissionStatus(s.ctx); state["state"] != string(permissionAsking) {
				t.Fatalf("%v", state)
			}
			if state := s.v.inputPermissionStatus(s.ctx); state["state"] != string(permissionAsking) {
				t.Fatalf("%v", state)
			}
			s.allow()
			s.answer <- dialogAnswer{remember: true}
			s.permissionStage.idle()
			s.look(s.ctx)
			if state, err := s.use(s.ctx, nil, click, portalType("abc")); err != nil || state["status"] != "ready" {
				t.Fatalf("%v %v", state, err)
			}
			if err := s.capture(s.ctx); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(s.asked, []string{"input mouse+keyboard"}) || len(s.screens) != 0 || len(s.grants) != 1 {
				t.Fatalf("dialogs %q, screens %v, grants %v", s.asked, s.screens, s.grants)
			}
			for _, state := range []map[string]any{s.v.screenPermissionStatus(s.ctx), s.v.inputPermissionStatus(s.ctx)} {
				if state["state"] != "granted" || state["remembered"] != true {
					t.Fatalf("%v", state)
				}
			}
			if _, err := s.use(s.as("other", "two"), "full", map[string]any{"type": "observe", "mode": "none"}); err == nil {
				t.Fatal("another person of Dotway sees the screen")
			}
		})
	}
}

// One window is never asked about unless the AI wants a picture of one window.
func TestTheWholeDisplayNeedsNoWindow(t *testing.T) {
	s := newPortalStage(t)
	_, err := s.use(s.ctx, "full", portalClick(400, 300), portalType("abc"), portalKey("enter"))
	s.wants(err, "SCREEN_PERMISSION_PENDING")
	s.allow()
	s.answer <- dialogAnswer{remember: true}
	s.permissionStage.idle()
	s.look(s.ctx)
	if state, err := s.use(s.ctx, "full", portalClick(400, 300), portalType("abc")); err != nil || state["status"] != "ready" {
		t.Fatalf("%v %v", state, err)
	}
	if slices.Contains(s.asked, "window") || len(s.asked) != 1 {
		t.Fatalf("%q", s.asked)
	}
}

// The person shared the display and left the switch for the input off.
func TestTheSwitchWasLeftOffInTheDialogForBoth(t *testing.T) {
	begin := func(remember bool) *portalStage {
		s := newPortalStage(t)
		s.wants(s.capture(s.ctx), "PENDING")
		s.allow()
		s.answer <- dialogAnswer{remember: remember, off: true}
		s.until("the card about the switch", func() bool { return len(s.cards) == 3 && !s.aside })
		if s.open != 0 {
			t.Fatal("the session is open, so no choice on the badge counts")
		}
		// Not settled yet: nothing works and Settings shows no permission.
		s.wants(s.capture(s.ctx), "PENDING")
		if state := s.v.screenPermissionStatus(s.ctx); state["state"] != string(permissionAsking) || state["remembered"] != false {
			t.Fatalf("%v", state)
		}
		return s
	}
	t.Run("pictures are enough", func(t *testing.T) {
		s := begin(true)
		if !s.card.SelectLocal(1) {
			t.Fatal("no such choice")
		}
		s.permissionStage.idle()
		if err := s.capture(s.ctx); err != nil {
			t.Fatal(err)
		}
		if s.dialogs != 1 || len(s.screens) != 1 || len(s.grants) != 0 {
			t.Fatalf("%d dialogs, screens %v, grants %v", s.dialogs, s.screens, s.grants)
		}
		_, err := s.use(s.ctx, nil, portalClick(400, 300))
		s.wants(err, "allowed pictures only")
		s.silent()
	})
	t.Run("the dialog again", func(t *testing.T) {
		s := begin(true)
		s.allow()
		if len(s.grants) != 0 {
			t.Fatal("the former answer stays while the dialog is open")
		}
		s.answer <- dialogAnswer{remember: true}
		s.permissionStage.idle()
		s.look(s.ctx)
		if state, err := s.use(s.ctx, nil, portalClick(400, 300)); err != nil || state["status"] != "ready" {
			t.Fatalf("%v %v", state, err)
		}
	})
	t.Run("nothing after all", func(t *testing.T) {
		for _, end := range []func(*portalStage){
			func(s *portalStage) { s.card.SelectLocal(2) },
			func(s *portalStage) { s.card.DeclineLocal() },
			func(s *portalStage) { s.allow(); s.answer <- dialogAnswer{err: computer.ErrConsentRequired} },
		} {
			s := begin(true)
			end(s)
			s.permissionStage.idle()
			s.wants(s.capture(s.ctx), "SCREEN_PERMISSION_DECLINED")
			if len(s.screens)+len(s.grants) != 0 {
				t.Fatalf("something stays: %v %v", s.screens, s.grants)
			}
		}
	})
	t.Run("Stop", func(t *testing.T) {
		s := begin(true)
		s.lease.press()
		s.permissionStage.idle()
		if s.stops.Load() != 1 || len(s.screens)+len(s.grants) != 0 {
			t.Fatalf("%d stops, %v %v", s.stops.Load(), s.screens, s.grants)
		}
	})
	t.Run("without the tick", func(t *testing.T) {
		// Nothing is left of such an answer once its session is closed.
		s := begin(false)
		if n := len(s.card.Prompt().Options); n != 2 {
			t.Fatalf("%d choices", n)
		}
	})
	t.Run("again and again", func(t *testing.T) {
		s := begin(true)
		for range permissionRetries {
			s.allow()
			s.answer <- dialogAnswer{remember: true, off: true}
			s.until("the next card", func() bool { return !s.aside })
		}
		if first := s.card.Prompt().Options[0].ID; first != "view" {
			t.Fatalf("the dialog can open for ever: %s", first)
		}
		s.card.SelectLocal(0)
		s.permissionStage.idle()
		if err := s.capture(s.ctx); err != nil {
			t.Fatal(err)
		}
	})
}

func TestShareWithoutADisplay(t *testing.T) {
	s := newPortalStage(t)
	s.wants(s.capture(s.ctx), "PENDING")
	s.allow()
	s.answer <- dialogAnswer{err: fmt.Errorf("%w: %w", computer.ErrUnavailable, computer.ErrNoDisplayChosen)}
	s.until("the card about the display", func() bool { return len(s.cards) == 3 && !s.aside })
	s.allow()
	s.answer <- dialogAnswer{remember: true}
	s.permissionStage.idle()
	if err := s.capture(s.ctx); err != nil || s.dialogs != 2 {
		t.Fatalf("%v, %d dialogs", err, s.dialogs)
	}
}

// Without the tick in GNOME one call may use the consent: pictures and input.
func TestTogetherForOneCall(t *testing.T) {
	s := newPortalStage(t)
	s.wants(s.capture(s.ctx), "PENDING")
	s.allow()
	s.answer <- dialogAnswer{}
	s.permissionStage.idle()
	s.until("held", func() bool { return s.open == 1 })
	state, err := s.use(s.ctx, "full", map[string]any{"type": "observe", "mode": "full"}, portalClick(400, 300), portalType("abc"))
	if err != nil || state["status"] != "ready" || state["image_width"] == nil {
		t.Fatalf("%v %v", state, err)
	}
	if got := s.events(); !slices.Contains(got, "type abc") {
		t.Fatalf("%q", got)
	}
	if s.open != 0 || len(s.sessions) != 1 || len(s.asked) != 1 {
		t.Fatalf("%d open, %d sessions, dialogs %q", s.open, len(s.sessions), s.asked)
	}
	s.wants(s.capture(s.ctx), "PENDING")
}

// GNOME keeps one consent, so it ends as one.
func TestTakingBackWhatWasGivenTogether(t *testing.T) {
	granted := func(t *testing.T, apart bool) *portalStage {
		s := newPortalStage(t)
		s.v.desk = &ScreenPermissionDesk{StateDir: t.TempDir(), Device: "device", Owner: ownerBinding("owner", "device")}
		if apart {
			owner, _ := s.v.screenShareOwner(s.ctx, permitScreen)
			s.screens[owner] = true
			_, err := s.use(s.ctx, nil, portalClick(400, 300))
			s.wants(err, "INPUT_PERMISSION_PENDING")
		} else {
			s.wants(s.capture(s.ctx), "PENDING")
		}
		s.allow()
		s.answer <- dialogAnswer{remember: true}
		s.permissionStage.idle()
		return s
	}
	items := func(s *portalStage) (screen, input ospermissions.Item) {
		list := s.v.permissionItems(s.ctx)
		return list[0], list[1]
	}
	for _, kind := range []permissionKind{permitScreen, permitInput} {
		s := granted(t, false)
		if screen, input := items(s); !screen.Granted || !input.Granted || !screen.Together || !input.Together {
			t.Fatalf("%+v %+v", screen, input)
		}
		s.v.forgetByPerson(s.ctx, kind)
		if screen, input := items(s); screen.Granted || input.Granted || len(s.screens)+len(s.grants) != 0 {
			t.Fatalf("taking %d back leaves %+v %+v", kind, screen, input)
		}
		// At once again, in one dialog.
		if code := s.v.askByPerson(s.ctx, kind, "person"); code != "" {
			t.Fatal(code)
		}
		if screen, input := items(s); screen.Pending != "badge" || input.Pending != "badge" {
			t.Fatalf("%+v %+v", screen, input)
		}
		s.allow()
		s.answer <- dialogAnswer{remember: true}
		s.permissionStage.idle()
		if screen, input := items(s); !screen.Granted || !input.Granted {
			t.Fatalf("%+v %+v", screen, input)
		}
	}
	// Pictures were allowed before, in a dialog of their own.
	s := granted(t, true)
	if screen, input := items(s); !screen.Together || input.Together {
		t.Fatalf("%+v %+v", screen, input)
	}
	s.v.forgetByPerson(s.ctx, permitInput)
	if screen, input := items(s); !screen.Granted || input.Granted || screen.Together {
		t.Fatalf("%+v %+v", screen, input)
	}
	s = granted(t, true)
	s.v.forgetByPerson(s.ctx, permitScreen)
	if screen, input := items(s); screen.Granted || input.Granted {
		t.Fatal("the AI still sees the screen that the person took back")
	}
}

func TestStopInTheTopBarEndsBoth(t *testing.T) {
	s := newPortalStage(t)
	s.wants(s.capture(s.ctx), "PENDING")
	s.allow()
	s.answer <- dialogAnswer{remember: true}
	s.permissionStage.idle()
	s.look(s.ctx)
	if state, err := s.use(s.ctx, nil, portalClick(400, 300)); err != nil || state["status"] != "ready" {
		t.Fatalf("%v %v", state, err)
	}
	close(s.sessions[len(s.sessions)-1].ended)
	s.until("the permission is gone", func() bool { return len(s.grants) == 0 })
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		s.v.permission.mu.Lock()
		told := s.v.permission.kind[permitScreen].last.state != ""
		s.v.permission.mu.Unlock()
		if told {
			break
		}
	}
	lease := s.lease
	s.wants(s.capture(s.ctx), "stopped the control in the top bar")
	_, err := s.use(s.ctx, nil, portalClick(400, 300))
	s.wants(err, "stopped the control in the top bar")
	if s.lease != lease {
		t.Fatal("a new request right after Stop")
	}
}

// The AI calls again before Dotway has settled why the session ended. It must not
// get another one meanwhile: the permission is still there.
func TestNoSessionRightAfterStopInTheTopBar(t *testing.T) {
	for name, next := range map[string]func(*portalStage) error{
		"a click":   func(s *portalStage) error { _, err := s.use(s.ctx, nil, portalClick(400, 300)); return err },
		"a picture": func(s *portalStage) error { return s.capture(s.ctx) },
	} {
		for _, parked := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, %v", name, parked), func(t *testing.T) {
				s := newPortalStage(t)
				s.wants(s.capture(s.ctx), "PENDING")
				s.allow()
				s.answer <- dialogAnswer{remember: true}
				s.permissionStage.idle()
				s.look(s.ctx)
				portalLockSettles = 120 * time.Millisecond // as on the desktop, where the lock shows up late
				if state, err := s.use(s.ctx, nil, portalClick(400, 300)); err != nil || state["status"] != "ready" {
					t.Fatalf("%v %v", state, err)
				}
				session := s.sessions[len(s.sessions)-1]
				if parked {
					close(session.ended)
				} else { // in the middle of a batch
					s.before = func(event string) {
						if event == "type xyz" {
							s.before = nil
							close(session.ended)
						}
					}
					if state, err := s.use(s.ctx, nil, portalType("abc"), portalType("xyz"), portalType("def")); err != nil || state["status"] == "ready" {
						t.Fatalf("%v %v", state, err)
					}
				}
				s.events()
				opened, pictures := len(s.sessions), s.pictures
				s.wants(next(s), "stopped the control in the top bar")
				if len(s.sessions) != opened || s.pictures != pictures {
					t.Fatalf("%d sessions, %d pictures after Stop", len(s.sessions)-opened, s.pictures-pictures)
				}
				s.silent()
			})
		}
	}
}

// The first connection, without any AI.
func TestTheFirstConnectionAsksForBoth(t *testing.T) {
	start := func(t *testing.T, dir string, prepare func(*portalStage)) *portalStage {
		s := newPortalStage(t)
		tick, settle := permissionDeskTick, permissionGuideSettle
		permissionDeskTick, permissionGuideSettle = 5*time.Millisecond, 5*time.Millisecond
		s.v.desk = &ScreenPermissionDesk{StateDir: dir, Version: "test", Device: "device", Owner: ownerBinding("owner", "device")}
		s.v.desk.Connected(new(atomic.Bool))
		if prepare != nil {
			prepare(s)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); s.v.followPermissionDesk(ctx) }()
		t.Cleanup(func() { cancel(); <-done; permissionDeskTick, permissionGuideSettle = tick, settle })
		return s
	}
	asked := func(s *portalStage) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.lease != nil
	}
	sees := func(s *portalStage) { s.screens[s.v.shareOwner(permitScreen, s.v.desk.Device, s.v.desk.Owner)] = true }
	older := func(t *testing.T) string { // the state that an older Agent left after its guide
		dir := t.TempDir()
		desk := ospermissions.NewDesk(dir, ospermissions.SystemGNOME, "qa8")
		if err := errors.Join(desk.GuideDone(), desk.Publish(ospermissions.Item{ID: computer.PermissionScreenRecording})); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Run("new profile", func(t *testing.T) {
		dir := t.TempDir()
		s := start(t, dir, nil)
		s.until("the badge", func() bool { return s.lease != nil })
		s.allow()
		s.answer <- dialogAnswer{remember: true}
		s.permissionStage.idle()
		if !slices.Equal(s.asked, []string{"input mouse+keyboard"}) {
			t.Fatalf("%q", s.asked)
		}
		if err := s.capture(s.ctx); err != nil {
			t.Fatal(err)
		}
		s.until("the guide is done", func() bool {
			state, err := ospermissions.Read(dir)
			return err == nil && len(state.Guide.Asked) == 2 && state.Items[0].Granted && state.Items[1].Granted
		})
		// The next Agent of this profile does not ask.
		next := start(t, dir, nil)
		time.Sleep(60 * time.Millisecond)
		if asked(next) {
			t.Fatal("asked at every start")
		}
	})
	t.Run("an earlier Dotway asked for the screen only", func(t *testing.T) {
		s := start(t, older(t), sees)
		s.until("the badge", func() bool { return s.lease != nil })
		if s.card.Prompt().Options[1].ID != "mouse" {
			t.Fatal("asked for what is there")
		}
		s.card.SelectLocal(2)
		s.permissionStage.idle()
		lease := s.lease
		time.Sleep(60 * time.Millisecond)
		if s.lease != lease {
			t.Fatal("asked again by itself")
		}
	})
	t.Run("the person had said no to the screen", func(t *testing.T) {
		s := start(t, older(t), nil)
		time.Sleep(60 * time.Millisecond)
		if asked(s) {
			t.Fatal("asked again")
		}
	})
	t.Run("everything is there", func(t *testing.T) {
		dir := older(t)
		s := start(t, dir, func(s *portalStage) {
			sees(s)
			s.grants[s.v.shareOwner(permitInput, s.v.desk.Device, s.v.desk.Owner)] = computer.InputGrant{Devices: portalBoth, Since: time.Unix(2, 0)}
		})
		s.until("the guide is done", func() bool { state, err := ospermissions.Read(dir); return err == nil && len(state.Guide.Asked) == 2 })
		if asked(s) {
			t.Fatal("asked for what is there")
		}
	})
	guided := func(dir string) bool {
		state, err := ospermissions.Read(dir)
		return err == nil && !state.Guide.FinishedAt.IsZero()
	}
	t.Run("locked, unlocked, locked again during the question", func(t *testing.T) {
		retry := permissionGuideRetry
		permissionGuideRetry = 10 * time.Millisecond
		t.Cleanup(func() { permissionGuideRetry = retry }) // after the one of start, which waits for the reader
		dir := t.TempDir()
		s := start(t, dir, func(s *portalStage) { s.locked.Store(true) })
		time.Sleep(40 * time.Millisecond)
		if asked(s) {
			t.Fatal("asked behind the lock")
		}
		s.locked.Store(false)
		s.until("the badge", func() bool { return s.lease != nil })
		first := s.lease
		s.locked.Store(true)
		s.until("the request ends", func() bool { return first.closed.Load() })
		time.Sleep(40 * time.Millisecond)
		if s.lease != first || guided(dir) {
			t.Fatal("asked behind the lock, or done without an answer")
		}
		s.locked.Store(false)
		s.until("the badge again", func() bool { return s.lease != first })
		s.card.SelectLocal(2)
		s.permissionStage.idle()
		s.until("the guide is done", func() bool { return guided(dir) })
	})
	t.Run("nobody is there", func(t *testing.T) {
		limit := permissionCardLimit
		permissionCardLimit = 150 * time.Millisecond
		dir := t.TempDir()
		s := start(t, dir, nil)
		s.until("the badge", func() bool { return s.lease != nil })
		lease := s.lease
		s.permissionStage.idle()
		time.Sleep(60 * time.Millisecond)
		if s.lease != lease || guided(dir) {
			t.Fatalf("asked again by itself, or done without an answer: %v", guided(dir))
		}
		// The next start of the Agent asks again, until somebody has answered.
		permissionCardLimit = limit
		next := start(t, dir, nil)
		next.until("the badge", func() bool { return next.lease != nil })
		next.viewOnly()
		next.answer <- dialogAnswer{remember: true}
		next.permissionStage.idle()
		next.until("the guide is done", func() bool { return guided(dir) })
		last := start(t, dir, sees)
		time.Sleep(60 * time.Millisecond)
		if asked(last) {
			t.Fatal("asked for the input that the person had left out")
		}
	})
	t.Run("an AI asks first", func(t *testing.T) {
		settle := permissionGuideSettle
		dir := t.TempDir()
		s := newPortalStage(t)
		s.v.desk = &ScreenPermissionDesk{StateDir: dir, Version: "test", Device: "device", Owner: ownerBinding("owner", "device")}
		s.v.desk.Connected(new(atomic.Bool))
		s.wants(s.capture(s.ctx), "PENDING")
		s.card.SelectLocal(2)
		s.permissionStage.idle()
		lease := s.lease
		tick := permissionDeskTick
		permissionDeskTick, permissionGuideSettle = 5*time.Millisecond, 5*time.Millisecond
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
		defer cancel()
		s.v.followPermissionDesk(ctx)
		permissionDeskTick, permissionGuideSettle = tick, settle
		if s.lease != lease || !guided(dir) {
			t.Fatal("asked again, or not done")
		}
	})
}

// GNOME is told later what it could not delete, never while a question is open.
func TestLeftoversWaitForAQuietMoment(t *testing.T) {
	s := newPortalStage(t)
	tick, settle, retry := permissionDeskTick, permissionGuideSettle, permissionGuideRetry
	permissionDeskTick, permissionGuideSettle, permissionGuideRetry = 5*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond
	s.v.desk = &ScreenPermissionDesk{StateDir: t.TempDir(), Version: "test", Device: "device", Owner: ownerBinding("owner", "device")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.v.followPermissionDesk(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		permissionDeskTick, permissionGuideSettle, permissionGuideRetry = tick, settle, retry
	})
	s.until("tried", func() bool { return s.leftovers.Load() > 1 })
	s.wants(s.capture(s.ctx), "PENDING")
	before := s.leftovers.Load()
	time.Sleep(60 * time.Millisecond)
	if s.leftovers.Load() != before {
		t.Fatal("tried during the question")
	}
	s.card.SelectLocal(2)
	s.permissionStage.idle()
	s.until("tried again", func() bool { return s.leftovers.Load() > before })
}

func TestAnotherRequestWaitsForTheFirst(t *testing.T) {
	s := newPortalStage(t)
	s.wants(s.capture(s.ctx), "SCREEN_PERMISSION_PENDING")
	// The same answer is one for the input, but not for one window.
	_, err := s.use(s.ctx, nil, map[string]any{"type": "observe", "mode": "window"})
	s.wants(err, "PENDING")
	s.v.desk = &ScreenPermissionDesk{StateDir: t.TempDir(), Device: "device", Owner: ownerBinding("owner", "device")}
	if s.lease == nil || s.dialogs != 0 {
		t.Fatal("a second request")
	}
	s.card.SelectLocal(2)
	s.permissionStage.idle()
	s.wants(s.capture(s.ctx), "SCREEN_PERMISSION_DECLINED")
	_, err = s.use(s.ctx, nil, portalClick(400, 300))
	if s.wants(err, "chose Not now"); !errors.Is(err, computer.ErrConsentRequired) {
		t.Fatal(err)
	}
}
