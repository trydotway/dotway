//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeCurtain struct{ events []string }

func (c *fakeCurtain) Stopped() <-chan struct{} { return nil }
func (c *fakeCurtain) Close() error             { return nil }
func (c *fakeCurtain) Conceal(context.Context) error {
	c.events = append(c.events, "conceal")
	return nil
}
func (c *fakeCurtain) Reveal() { c.events = append(c.events, "reveal") }

type shareStage struct {
	t       *testing.T
	client  *waylandScreenCastClient
	portal  *w12PortalFixture
	owner   ScreenShareOwner
	source  *w12PixelFrameSource
	curtain *fakeCurtain
}

func newShareStage(t *testing.T) *shareStage {
	client, portal := w12ScreenCastFixture(t)
	portal.setTick(true)
	return &shareStage{t: t, client: client, portal: portal, curtain: &fakeCurtain{},
		owner:  ScreenShareOwner{File: filepath.Join(t.TempDir(), "dotway", "screen-share.json"), Device: "device", Actor: "owner", ComputerUse: 7},
		source: &w12PixelFrameSource{frame: image.NewRGBA(image.Rect(0, 0, 2, 1))}}
}

func (s *shareStage) ask() *waylandHeldShare {
	s.t.Helper()
	held, err := askWaylandShare(s.t.Context(), s.client.conn, s.owner, alwaysUnlocked)
	if err != nil {
		s.t.Fatal(err)
	}
	return held
}

func (s *shareStage) picture(owner ScreenShareOwner, held HeldScreenShare) error {
	ctx := WithCaptureCurtain(WithScreenShare(s.t.Context(), owner, held), s.curtain)
	img, err := captureWaylandShare(ctx, s.client.conn, s.source, alwaysUnlocked, nil)
	if (err == nil) != (img != nil) {
		s.t.Fatalf("img=%v err=%v", img, err)
	}
	return err
}

func (s *shareStage) token() string {
	record, err := readScreenShare(s.owner.File)
	if err != nil {
		return ""
	}
	return record.Token
}

func (s *shareStage) dialogs() int {
	s.portal.mu.Lock()
	defer s.portal.mu.Unlock()
	return s.portal.dialogs
}

func (s *shareStage) known() int {
	s.portal.mu.Lock()
	defer s.portal.mu.Unlock()
	return len(s.portal.remembered)
}

func TestScreenShareIsAskedOnceAndRestoredAfterwards(t *testing.T) {
	s := newShareStage(t)
	held := s.ask()
	if !held.Remembered() || s.dialogs() != 1 {
		t.Fatalf("remembered=%v dialogs=%d", held.Remembered(), s.dialogs())
	}
	info, err := os.Stat(s.owner.File)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", info, err)
	}
	var report CaptureReport
	begin := time.Now()
	if _, err := captureWaylandShare(WithCaptureReport(WithCaptureCurtain(WithScreenShare(t.Context(), s.owner, held), s.curtain), &report), s.client.conn, s.source, alwaysUnlocked, nil); err != nil {
		t.Fatal(err)
	}
	if report.At.Before(begin) || report.At.After(time.Now()) {
		t.Fatalf("time of the picture: %v", report.At)
	}
	seen := map[string]bool{s.token(): true}
	for i := range 9 {
		if err := s.picture(s.owner, nil); err != nil {
			t.Fatalf("picture %d: %v", i+2, err)
		}
		if token := s.token(); token == "" || seen[token] {
			t.Fatalf("picture %d: the token was not renewed", i+2)
		} else {
			seen[token] = true
		}
	}
	if s.dialogs() != 1 || s.known() != 1 || s.source.callCount() != 10 {
		t.Fatalf("dialogs=%d tokens in the desktop=%d frames=%d", s.dialogs(), s.known(), s.source.callCount())
	}
	// Every picture has a session of its own, and none is left open.
	calls, closed := s.portal.seen()
	sessions := strings.Count(strings.Join(calls, " "), "CreateSession")
	for end := time.Now().Add(time.Second); closed < sessions && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		_, closed = s.portal.seen()
	}
	if closed < sessions {
		t.Fatalf("%d of %d sessions closed", closed, sessions)
	}
	if got := strings.Join(s.curtain.events[:4], " "); got != "conceal reveal conceal reveal" {
		t.Fatalf("badge: %s", got)
	}
	if since, ok := (x11{}).RememberedScreenShare(s.owner); !ok || time.Since(since) > time.Minute {
		t.Fatalf("since=%v ok=%v", since, ok)
	}
}

func TestScreenShareWithoutTheTickIsGoodForOnePicture(t *testing.T) {
	s := newShareStage(t)
	s.portal.setTick(false)
	held := s.ask()
	if held.Remembered() || s.token() != "" {
		t.Fatal("a choice that GNOME does not remember was stored")
	}
	if err := s.picture(s.owner, held); err != nil {
		t.Fatal(err)
	}
	if err := s.picture(s.owner, nil); !errors.Is(err, ErrScreenShareAgain) || s.source.callCount() != 1 {
		t.Fatalf("second picture: %v", err)
	}
	if err := s.picture(s.owner, held); err == nil {
		t.Fatal("a closed session gave a second picture")
	}
}

func TestScreenShareBelongsToOneOwner(t *testing.T) {
	s := newShareStage(t)
	_ = s.ask().Close()
	for name, change := range map[string]func(*ScreenShareOwner){
		"device": func(o *ScreenShareOwner) { o.Device = "other" }, "actor": func(o *ScreenShareOwner) { o.Actor = "other" },
		"Computer Use turned off and on": func(o *ScreenShareOwner) { o.ComputerUse++ }, "nobody": func(o *ScreenShareOwner) { o.Actor = "" },
	} {
		other := s.owner
		change(&other)
		if _, ok := (x11{}).RememberedScreenShare(other); ok {
			t.Errorf("%s: found the permission", name)
		}
		if err := s.picture(other, nil); !errors.Is(err, ErrScreenShareAgain) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if s.source.callCount() != 0 || s.token() == "" {
		t.Fatal("a foreign call read a frame or spent the token")
	}
}

func TestScreenShareFileMustBePrivate(t *testing.T) {
	s := newShareStage(t)
	_ = s.ask().Close()
	if err := os.Chmod(s.owner.File, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.picture(s.owner, nil); !errors.Is(err, ErrScreenShareAgain) {
		t.Fatalf("readable by others: %v", err)
	}
	real := s.owner.File + ".real"
	if err := errors.Join(os.Chmod(s.owner.File, 0o600), os.Rename(s.owner.File, real), os.Symlink(real, s.owner.File)); err != nil {
		t.Fatal(err)
	}
	if err := s.picture(s.owner, nil); !errors.Is(err, ErrScreenShareAgain) {
		t.Fatalf("symbolic link: %v", err)
	}
}

// Another display, or a choice deleted in the desktop: GNOME shows its dialog
// again instead of answering at once. That dialog must not stay without the
// badge that explains it.
func TestScreenShareThatGNOMENoLongerAccepts(t *testing.T) {
	s := newShareStage(t)
	_ = s.ask().Close()
	s.portal.mu.Lock()
	clear(s.portal.remembered)
	s.portal.mu.Unlock()
	s.portal.setSilent("Start")
	begin := time.Now()
	err := s.picture(s.owner, nil)
	if took := time.Since(begin); !errors.Is(err, ErrScreenShareAgain) || took < portalRestoreLimit || took > portalRestoreLimit+time.Second {
		t.Fatalf("err=%v took=%s", err, took)
	}
	eventuallyClosed(t, s.portal)
	if s.token() != "" || s.source.callCount() != 0 {
		t.Fatal("the refused token is still on file, or a frame was read")
	}
}

func TestScreenShareRefusedOrLocked(t *testing.T) {
	s := newShareStage(t)
	s.portal.setResponse("Start", 1)
	if _, err := askWaylandShare(t.Context(), s.client.conn, s.owner, alwaysUnlocked); !errors.Is(err, ErrConsentRequired) || s.token() != "" {
		t.Fatalf("Cancel in the dialog: %v", err)
	}
	s.portal.setResponse("Start", 0)
	checks := 0
	locks := func(context.Context) error {
		if checks++; checks > 1 {
			return ErrProtectedSurface
		}
		return nil
	}
	if _, err := askWaylandShare(t.Context(), s.client.conn, s.owner, locks); !errors.Is(err, ErrProtectedSurface) || s.token() != "" {
		t.Fatalf("locked during the dialog: %v", err)
	}
	_ = s.ask().Close()
	ctx := WithCaptureCurtain(WithScreenShare(t.Context(), s.owner, nil), s.curtain)
	if _, err := captureWaylandShare(ctx, s.client.conn, s.source, func(context.Context) error { return ErrProtectedSurface }, nil); !errors.Is(err, ErrProtectedSurface) {
		t.Fatalf("locked before the picture: %v", err)
	}
	if s.token() == "" || s.source.callCount() != 0 {
		t.Fatal("a locked screen spent the permission or gave a frame")
	}
	if _, err := captureWaylandShare(WithScreenShare(t.Context(), s.owner, nil), s.client.conn, s.source, alwaysUnlocked, nil); err == nil || s.token() == "" {
		t.Fatal("a picture without a badge to conceal was taken")
	}
}

func TestScreenShareForgotten(t *testing.T) {
	s := newShareStage(t)
	_ = s.ask().Close()
	before := s.dialogs()
	forgetWaylandShare(t.Context(), s.client.conn, s.owner.File)
	if s.token() != "" || s.known() != 0 || s.dialogs() != before {
		t.Fatalf("token=%q in the desktop=%d dialogs=%d", s.token(), s.known(), s.dialogs()-before)
	}
	if err := s.picture(s.owner, nil); !errors.Is(err, ErrScreenShareAgain) {
		t.Fatal(err)
	}
	// Without the desktop the file still goes.
	_ = s.ask().Close()
	forgetWaylandShare(t.Context(), nil, s.owner.File)
	if _, err := os.Lstat(s.owner.File); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the file stayed")
	}
}

// The stop button of GNOME, next to the clock.
func TestScreenShareStoppedInGNOME(t *testing.T) {
	s := newShareStage(t)
	_ = s.ask().Close()
	blocking := &w12BlockingFrameSource{started: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		ctx := WithCaptureCurtain(WithScreenShare(t.Context(), s.owner, nil), s.curtain)
		_, err := captureWaylandShare(ctx, s.client.conn, blocking, alwaysUnlocked, nil)
		done <- err
	}()
	<-blocking.started
	s.portal.mu.Lock()
	session := s.portal.session
	s.portal.mu.Unlock()
	if err := s.portal.conn.Emit(session, portalSessionIface+".Closed"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a picture after the person ended the sharing")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the picture did not end")
	}
	if s.token() != "" || s.known() != 0 {
		t.Fatal("the permission outlived the person's stop")
	}
}

func TestScreenShareCancelledCallKeepsTheNewToken(t *testing.T) {
	s := newShareStage(t)
	_ = s.ask().Close()
	old := s.token()
	ctx, cancel := context.WithCancel(t.Context())
	s.portal.mu.Lock()
	s.portal.onSelect = cancel // right after the desktop has spent the token
	s.portal.mu.Unlock()
	_, err := captureWaylandShare(WithCaptureCurtain(WithScreenShare(ctx, s.owner, nil), s.curtain), s.client.conn, s.source, alwaysUnlocked, nil)
	if err == nil {
		t.Fatal("a cancelled call gave a picture")
	}
	if token := s.token(); token == "" || token == old {
		t.Fatalf("the permission was lost: old=%v", token == old)
	}
	if err := s.picture(s.owner, nil); err != nil {
		t.Fatal(err)
	}
}

func TestScreenShareTokenStaysOutOfErrors(t *testing.T) {
	s := newShareStage(t)
	_ = s.ask().Close()
	token := s.token()
	s.portal.setResponse("Start", 2)
	if err := s.picture(s.owner, nil); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("err=%v", err)
	}
}

func TestOrdinaryPortalUseStillRemembersNothing(t *testing.T) {
	client, portal := w12ScreenCastFixture(t)
	portal.setTick(true)
	grant, err := client.OpenMonitor(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer grant.Close(context.Background())
	portal.mu.Lock()
	defer portal.mu.Unlock()
	if grant.Restore != "" || portal.lastPersistMode != 0 || len(portal.remembered) != 0 {
		t.Fatalf("restore=%q persist=%d", grant.Restore, portal.lastPersistMode)
	}
}
