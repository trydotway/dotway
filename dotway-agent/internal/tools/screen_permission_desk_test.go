package tools

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/ospermissions"
)

// deskStage is a device with a running Agent, and a person who also uses
// Settings or the command line.
type deskStage struct {
	*permissionStage
	dir   string
	leave func()
	notes chan string
}

func newDeskStage(t *testing.T, connected bool) *deskStage {
	s := &deskStage{permissionStage: newPermissionStage(t), dir: t.TempDir(), notes: make(chan string, 64)}
	tick, settle := permissionDeskTick, permissionGuideSettle
	permissionDeskTick, permissionGuideSettle = 5*time.Millisecond, 5*time.Millisecond
	s.v.desk = &ScreenPermissionDesk{StateDir: s.dir, Version: "test", Device: "device", Owner: ownerBinding("owner", "device"), Enrollment: "enr-1"}
	s.v.permissionLog = func(outcome string, details map[string]any) {
		how, _ := details["how"].(string)
		s.notes <- outcome + " " + how + " " + details["by"].(string)
	}
	if connected {
		s.v.desk.Connected(new(atomic.Bool))
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	s.leave = func() { cancel(); <-done }
	go func() { defer close(done); s.v.followPermissionDesk(ctx) }()
	t.Cleanup(func() { s.leave(); permissionDeskTick, permissionGuideSettle = tick, settle })
	return s
}

func (s *deskStage) item() ospermissions.Item {
	state, err := ospermissions.Read(s.dir)
	if err != nil {
		return ospermissions.Item{}
	}
	return state.Items[0]
}

func (s *deskStage) shows(what string, met func(ospermissions.Item) bool) {
	s.t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(3 * time.Millisecond) {
		if met(s.item()) {
			return
		}
	}
	s.t.Fatalf("Settings never shows %s: %+v", what, s.item())
}

func (s *deskStage) press() { // Allow in Settings
	s.t.Helper()
	if err := ospermissions.Ask(s.t.Context(), s.dir, computer.PermissionScreenRecording); err != nil {
		s.t.Fatal(err)
	}
}

func (s *deskStage) ended() {
	s.t.Helper()
	s.idle()
	s.shows("the end", func(i ospermissions.Item) bool { return i.Pending == "" })
}

// Found on a real GNOME: "Not now", then the person wants it after all. Neither
// Settings nor forget reached the running Agent.
func TestThePersonCanAskAgainAtOnceAfterNotNow(t *testing.T) {
	for name, again := range map[string]func(*deskStage){
		"in Settings": func(s *deskStage) { s.press() },
		"forget, then a picture": func(s *deskStage) {
			if err := ospermissions.Forget(s.t.Context(), s.dir, computer.PermissionScreenRecording); err != nil {
				s.t.Fatal(err)
			}
			s.wants(s.capture(s.ctx), "SCREEN_PERMISSION_PENDING")
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newDeskStage(t, false)
			s.wants(s.capture(s.ctx), "SCREEN_PERMISSION_PENDING")
			s.card.SelectLocal(1)
			s.ended()
			s.shows("the refusal", func(i ospermissions.Item) bool { return i.Last == "declined" && !i.Granted })
			err := s.capture(s.ctx)
			s.wants(err, "SCREEN_PERMISSION_DECLINED")
			s.wants(err, "chose Not now on the badge")
			s.wants(err, " seconds, or they allow it at once in Dotway")
			before := s.lease

			again(s)
			s.shows("the badge", func(i ospermissions.Item) bool { return i.Pending == "badge" })
			if s.lease == before || s.pictures != 0 || s.dialogs != 0 || s.stored != nil {
				t.Fatal("not a new request, or more than a request")
			}
			s.allow()
			s.shows("the dialog", func(i ospermissions.Item) bool { return i.Pending == "system_dialog" && !i.Granted })
			s.answer <- dialogAnswer{remember: true}
			s.shows("the permission", func(i ospermissions.Item) bool { return i.Granted && i.Pending == "" && i.Last == "" })
			if err := s.capture(s.ctx); err != nil || s.pictures != 1 || s.dialogs != 1 {
				t.Fatalf("err=%v pictures=%d dialogs=%d", err, s.pictures, s.dialogs)
			}
		})
	}
}

// Without the person nothing gets around the pause.
func TestAnAIStillWaitsAfterARefusal(t *testing.T) {
	s := newDeskStage(t, false)
	s.wants(s.capture(s.ctx), "PENDING")
	s.allow()
	s.answer <- dialogAnswer{err: computer.ErrConsentRequired}
	s.ended()
	lease := s.lease
	for range 3 {
		err := s.capture(s.ctx)
		s.wants(err, "cancelled the dialog of the desktop")
		if !errors.Is(err, computer.ErrConsentRequired) || s.lease != lease {
			t.Fatalf("err=%v", err)
		}
	}
	for _, want := range []string{"asked badge ai", "asked system_dialog ai", "declined system_dialog_cancelled ai"} {
		if got := <-s.notes; got != want {
			t.Fatalf("log: %q, want %q", got, want)
		}
	}
}

func TestSettingsCannotGoAroundTheOwnerOrTheScreenLock(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(*deskStage)
		code   string
	}{
		"Computer Use off": {func(s *deskStage) { s.blocked.Store(true) }, permissionOff},
		"locked":           {func(s *deskStage) { s.locked.Store(true) }, permissionLocked},
		"no owner":         {func(s *deskStage) { s.v.desk.Owner = "" }, permissionNoOwner},
		"question open":    {func(s *deskStage) { s.v.prompts.active = &badgePromptRecord{} }, permissionBusy},
	} {
		t.Run(name, func(t *testing.T) {
			s := newPermissionStage(t)
			s.v.desk = &ScreenPermissionDesk{StateDir: t.TempDir(), Device: "device", Owner: ownerBinding("owner", "device")}
			tc.before(&deskStage{permissionStage: s})
			if code := s.v.askByPerson(t.Context(), permitScreen, "person"); code != tc.code || s.lease != nil || s.dialogs != 0 {
				t.Fatalf("code=%q lease=%v dialogs=%d", code, s.lease, s.dialogs)
			}
		})
	}
}

func TestSettingsTakesThePermissionBack(t *testing.T) {
	granted := func(t *testing.T) *deskStage {
		s := newDeskStage(t, false)
		s.press()
		s.allow()
		s.answer <- dialogAnswer{remember: true}
		s.shows("the permission", func(i ospermissions.Item) bool { return i.Granted && !i.Since.IsZero() })
		s.ended()
		return s
	}
	t.Run("already there", func(t *testing.T) {
		s := granted(t)
		var refused *ospermissions.RequestError
		if err := ospermissions.Ask(t.Context(), s.dir, computer.PermissionScreenRecording); !errors.As(err, &refused) || refused.Code != permissionAlready {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("forget", func(t *testing.T) {
		s := granted(t)
		if err := ospermissions.Forget(t.Context(), s.dir, computer.PermissionScreenRecording); err != nil {
			t.Fatal(err)
		}
		if i := s.item(); i.Granted || i.Last != "" || s.stored != nil {
			t.Fatalf("%+v", i)
		}
		s.wants(s.capture(s.ctx), "PENDING")
	})
	t.Run("forget ends an open request", func(t *testing.T) {
		s := newDeskStage(t, false)
		s.wants(s.capture(s.ctx), "PENDING")
		s.allow()
		if err := ospermissions.Forget(t.Context(), s.dir, computer.PermissionScreenRecording); err != nil {
			t.Fatal(err)
		}
		s.ended()
		if !s.lease.closed.Load() || s.stored != nil || s.open != 0 {
			t.Fatal("the request stays")
		}
	})
	t.Run("Computer Use off without a call", func(t *testing.T) {
		s := granted(t)
		s.blocked.Store(true)
		s.shows("the block", func(i ospermissions.Item) bool { return !i.Granted && i.Blocked == permissionOff })
		s.until("the token is gone", func() bool { return s.stored == nil })
	})
	t.Run("a new sign-in", func(t *testing.T) {
		s := granted(t)
		s.leave()
		s.v.desk.Enrollment = "enr-2"
		s.wants(s.capture(s.ctx), "PENDING")
	})
	t.Run("another Dotway user", func(t *testing.T) {
		s := granted(t)
		s.wants(s.capture(s.as("other", "two")), "PENDING")
	})
}

func TestFirstConnectionAsksOnce(t *testing.T) {
	s := newDeskStage(t, true)
	s.shows("the badge", func(i ospermissions.Item) bool { return i.Pending == "badge" })
	if s.dialogs != 0 || s.stored != nil {
		t.Fatal("more than a question")
	}
	first := s.lease
	s.card.SelectLocal(1)
	s.ended()
	time.Sleep(60 * time.Millisecond)
	if s.lease != first {
		t.Fatal("asked again by itself")
	}
	if state, err := ospermissions.Read(s.dir); err != nil || state.Guide.FinishedAt.IsZero() {
		t.Fatalf("%+v %v", state, err)
	}
	s.leave()
	if state, _ := ospermissions.Read(s.dir); !state.UpdatedAt.IsZero() {
		t.Fatal("the state looks as if an Agent still ran")
	}

	// The next start of the Agent, same profile.
	next := newPermissionStage(t)
	next.v.desk = &ScreenPermissionDesk{StateDir: s.dir, Device: "device", Owner: ownerBinding("owner", "device")}
	next.v.desk.Connected(new(atomic.Bool))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	next.v.followPermissionDesk(ctx)
	if next.lease != nil {
		t.Fatal("asked at every start")
	}
}

func TestFirstConnectionWaitsForComputerUse(t *testing.T) {
	s := newPermissionStage(t)
	s.blocked.Store(true)
	s.v.desk = &ScreenPermissionDesk{StateDir: t.TempDir(), Device: "device", Owner: ownerBinding("owner", "device")}
	if flow, settled := s.v.guidePermission(t.Context(), false); flow != nil || settled || s.lease != nil {
		t.Fatal("asked, or settled, while Computer Use is off")
	}
	s.blocked.Store(false)
	if flow, settled := s.v.guidePermission(t.Context(), false); flow == nil || settled || s.lease == nil {
		t.Fatal("not asked after the owner turned Computer Use on")
	}
}

// The value is what enrollmentOwnerBinding of the Gateway gives.
func TestOwnerBindingIsTheOneOfTheGateway(t *testing.T) {
	if got := ownerBinding(" usr-1 ", "pc000000000000000001"); got != "own-be282b202f64d225865d320f5825d70e" {
		t.Fatal(got)
	}
	if ownerBinding("", "pc1") != "" || ownerBinding("usr-1", " ") != "" {
		t.Fatal("nobody has a binding")
	}
}
