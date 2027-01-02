//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// controlStage: one dialog of GNOME gave the display, the mouse and the keyboard.
type controlStage struct {
	*inputPortal
	desk    *dbus.Conn
	input   ScreenShareOwner
	screen  ScreenShareOwner
	source  *w12PixelFrameSource
	curtain *fakeCurtain
}

func newControlStage(t *testing.T) *controlStage {
	s := &controlStage{inputPortal: newInputPortal(t), curtain: &fakeCurtain{}, source: &w12PixelFrameSource{frame: image.NewRGBA(image.Rect(0, 0, 1920, 1080))}}
	s.desk, s.input = s.client(), s.owner()
	s.screen = s.input
	s.screen.File = filepath.Join(filepath.Dir(s.input.File), "screen-share.json")
	return s
}

func (s *controlStage) picture(ctx context.Context, owner ScreenShareOwner, held HeldScreenShare, region *image.Rectangle) (image.Image, error) {
	return captureWaylandShare(WithCaptureCurtain(WithScreenShare(ctx, owner, held), s.curtain), s.desk, s.source, alwaysUnlocked, region)
}

func (s *controlStage) sessions() (opened, closed int) {
	calls, closed := s.portal.seen()
	for _, call := range calls {
		if call == "CreateSession" {
			opened++
		}
	}
	return opened, closed
}

func TestOneDialogForPicturesAndInput(t *testing.T) {
	s := newControlStage(t)
	_ = s.ask(s.desk, s.input, both).Close()
	for i := range 3 {
		var report CaptureReport
		img, err := s.picture(WithCaptureReport(t.Context(), &report), s.input, nil, nil)
		if err != nil || img.Bounds().Dx() != 1920 {
			t.Fatalf("picture %d: %v", i, err)
		}
		if report.Display != image.Rect(10, 20, 1930, 1100) {
			t.Fatalf("display %v", report.Display)
		}
	}
	part := image.Rect(110, 120, 210, 170)
	if img, err := s.picture(t.Context(), s.input, nil, &part); err != nil || img.Bounds().Size() != part.Size() {
		t.Fatalf("a part: %v", err)
	}
	input, err := restoreWaylandInput(t.Context(), s.desk, s.input, false)
	if err != nil || input.grant.Devices != both || !input.grant.Pictures {
		t.Fatal(err)
	}
	if err := input.Move(t.Context(), 110, 220); err != nil {
		t.Fatal(err)
	}
	_ = input.Close()
	if now := s.seen(); now.dialogs != 1 || now.remembered != 1 {
		t.Fatalf("%d dialogs, %d tokens in the desktop", now.dialogs, now.remembered)
	}
	if len(s.curtain.events) < 8 || s.curtain.events[0] != "conceal" {
		t.Fatalf("badge: %v", s.curtain.events)
	}
	if opened, closed := s.sessions(); closed < opened {
		t.Fatalf("%d sessions opened, %d closed", opened, closed)
	}
}

// While Dotway works in a session its pictures come out of it. One that cannot
// give a picture is no reason to fail, and none to forget anything.
func TestPicturesOutOfTheOpenSession(t *testing.T) {
	s := newControlStage(t)
	_ = s.ask(s.desk, s.input, both).Close()
	open, err := restoreWaylandInput(t.Context(), s.desk, s.input, false)
	if err != nil {
		t.Fatal(err)
	}
	openControls.Store(s.input, open)
	before, _ := s.sessions()
	for range 3 {
		if _, err := s.picture(t.Context(), s.input, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if after, _ := s.sessions(); after != before {
		t.Fatalf("%d sessions for pictures beside the open one", after-before)
	}
	// Stop in the top bar while a picture is read: no other session for it.
	s.source.before = func() {
		_ = s.conn.Emit(open.session, portalSessionIface+".Closed", map[string]dbus.Variant{})
		<-open.ended
	}
	if _, err := s.picture(t.Context(), s.input, nil, nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a picture after the desktop ended the session: %v", err)
	}
	s.source.before = nil
	if after, _ := s.sessions(); after != before {
		t.Fatal("another session right after Stop")
	}
	if open, err = restoreWaylandInput(t.Context(), s.desk, s.input, false); err != nil {
		t.Fatal(err)
	}
	openControls.Store(s.input, open)
	before++
	other := s.input
	other.Actor = "other"
	if _, err := s.picture(t.Context(), other, nil, nil); !errors.Is(err, ErrScreenShareAgain) {
		t.Fatalf("somebody else sees it: %v", err)
	}
	_ = open.Close()
	if openControl(s.input) != nil {
		t.Fatal("a closed session is offered")
	}
	if _, err := s.picture(t.Context(), s.input, nil, nil); err != nil {
		t.Fatal(err)
	}
	if after, _ := s.sessions(); after != before+1 {
		t.Fatalf("%d sessions after it", after-before)
	}
	if _, err := os.Stat(s.input.File); err != nil {
		t.Fatal(err)
	}
}

func TestPicturesOnlyAfterTheSwitchWasLeftOff(t *testing.T) {
	s := newControlStage(t)
	s.with(func() { s.refuse = true })
	_ = s.ask(s.desk, s.input, both).Close()
	// An earlier permission for pictures ends with the new one.
	_ = s.portal
	if err := keepPicturesOnly(t.Context(), s.desk, s.input, s.screen); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.input.File); err == nil {
		t.Fatal("the file for input is still there")
	}
	if _, ok := (x11{}).RememberedScreenShare(s.screen); !ok {
		t.Fatal("no permission for pictures")
	}
	if _, ok := (x11{}).RememberedInputShare(s.input); ok {
		t.Fatal("a permission for input")
	}
	for range 2 {
		if _, err := s.picture(t.Context(), s.screen, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if now := s.seen(); now.dialogs != 1 || now.remembered != 1 {
		t.Fatalf("%+v", now)
	}
	// Now the input as well, in a dialog of its own. Cancelled, the pictures stay.
	s.portal.setResponse("Start", 1)
	if _, err := askWaylandInput(t.Context(), s.desk, s.input, both, alwaysUnlocked); !errors.Is(err, ErrConsentRequired) {
		t.Fatal(err)
	}
	s.portal.setResponse("Start", 0)
	if _, err := s.picture(t.Context(), s.screen, nil, nil); err != nil {
		t.Fatal(err)
	}
	forgetWaylandShare(t.Context(), s.desk, s.screen.File)
	if now := s.seen(); now.remembered != 0 {
		t.Fatal("GNOME still remembers it")
	}
	if _, err := s.picture(t.Context(), s.screen, nil, nil); !errors.Is(err, ErrScreenShareAgain) {
		t.Fatal(err)
	}
	// With the input on, or for somebody else, it is not for pictures only.
	s.with(func() { s.refuse = false })
	_ = s.ask(s.desk, s.input, both).Close()
	if err := keepPicturesOnly(t.Context(), s.desk, s.input, s.screen); !errors.Is(err, ErrScreenShareAgain) {
		t.Fatal(err)
	}
	if _, ok := (x11{}).RememberedInputShare(s.input); !ok {
		t.Fatal("the permission is gone")
	}
}

func TestOneConsentForOneCall(t *testing.T) {
	s := newControlStage(t)
	s.portal.setTick(false)
	held := s.ask(s.desk, s.input, both)
	kept := WithScreenShareKept(t.Context())
	for range 2 {
		if _, err := s.picture(kept, s.screen, held, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := held.session.Move(t.Context(), 110, 220); err != nil {
		t.Fatal(err)
	}
	if _, err := s.picture(t.Context(), s.screen, held, nil); err != nil { // the only picture of its call
		t.Fatal(err)
	}
	if !signalledInput(held.session) {
		t.Fatal("the session stays open")
	}
	if _, err := s.picture(t.Context(), s.screen, held, nil); err == nil {
		t.Fatal("a closed session gave a picture")
	}
}

func TestPicturesStopWithTheSessionAndTheLock(t *testing.T) {
	s := newControlStage(t)
	_ = s.ask(s.desk, s.input, both).Close()
	_, err := captureWaylandShare(WithCaptureCurtain(WithScreenShare(t.Context(), s.input, nil), s.curtain), s.desk, s.source, func(context.Context) error { return ErrProtectedSurface }, nil)
	if !errors.Is(err, ErrProtectedSurface) || s.source.callCount() != 0 {
		t.Fatalf("locked: %v", err)
	}
	calls := 0
	_, err = captureWaylandShare(WithCaptureCurtain(WithScreenShare(t.Context(), s.input, nil), s.curtain), s.desk, s.source, func(context.Context) error {
		if calls++; calls > 1 {
			return ErrProtectedSurface
		}
		return nil
	}, nil)
	if !errors.Is(err, ErrProtectedSurface) {
		t.Fatalf("locked meanwhile: %v", err)
	}
	if _, ok := (x11{}).RememberedInputShare(s.input); !ok {
		t.Fatal("the lock took the permission")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.picture(ctx, s.input, nil, nil); err == nil {
		t.Fatal("a picture after Stop")
	}
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if opened, closed := s.sessions(); closed >= opened {
			return
		}
	}
	t.Fatal("a session stays open")
}
