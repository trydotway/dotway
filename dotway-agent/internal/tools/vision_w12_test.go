package tools

import (
	"context"
	"errors"
	"image"
	"image/color"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

type w12WatchBackend struct {
	captures atomic.Int64
}

func (*w12WatchBackend) CheckCaptureSession(context.Context) error { return nil }
func (b *w12WatchBackend) Capture(context.Context, *image.Rectangle) (image.Image, error) {
	b.captures.Add(1)
	im := image.NewRGBA(image.Rect(0, 0, 320, 180))
	for y := 0; y < 180; y++ {
		for x := 0; x < 320; x++ {
			im.SetRGBA(x, y, color.RGBA{R: uint8(x % 251), G: uint8(y % 239), B: 90, A: 255})
		}
	}
	return im, nil
}
func (*w12WatchBackend) ActiveWindow(context.Context) (computer.Window, error) {
	return computer.Window{Title: "fixture", Bounds: computer.Bounds{Width: 320, Height: 180}, Controllable: true}, nil
}
func (*w12WatchBackend) Displays(context.Context) ([]computer.Display, error) {
	return []computer.Display{{ID: "fixture", Primary: true, Bounds: computer.Bounds{Width: 320, Height: 180}}}, nil
}
func (*w12WatchBackend) Click(context.Context, image.Point, string, bool) error { return nil }
func (*w12WatchBackend) Type(context.Context, string, time.Duration) error      { return nil }
func (*w12WatchBackend) ReadClipboard(context.Context) (string, error)          { return "", nil }
func (*w12WatchBackend) WriteClipboard(context.Context, string) error           { return nil }

func waitForW12(t *testing.T, timeout time.Duration, predicate func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if predicate() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not reached before timeout")
}

func TestW12WatcherCapturesPeriodicallyReusesUnchangedEncodingAndClearsOnStop(t *testing.T) {
	backend := &w12WatchBackend{}
	blocked := atomic.Bool{}
	v := &visionRuntime{
		backend: backend, calls: make(chan struct{}, 1), watches: make(map[desktopActor]*desktopWatch),
		blocked: blocked.Load,
	}
	sessionDone := make(chan struct{})
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{
		DeviceID: "fixture-device", Actor: "fixture-owner", ComputerUse: true, SessionDone: sessionDone,
	})
	result, err := v.screenWatchChanges(ctx, map[string]any{
		"enabled": true, "interval_ms": 400, "format": "webp", "max_edge": 320, "quality": 78,
	})
	if err != nil {
		t.Fatal(err)
	}
	meta := result.(map[string]any)["structuredContent"].(map[string]any)
	if meta["interval_ms"] != 400 || meta["format"] != "webp" || backend.captures.Load() != 1 {
		t.Fatalf("watch start metadata=%v captures=%d", meta, backend.captures.Load())
	}
	owner, _ := desktopScope(ctx)
	v.watchMu.Lock()
	first := *v.watches[owner].frame
	v.watchMu.Unlock()

	waitForW12(t, 2*time.Second, func() bool {
		v.watchMu.Lock()
		defer v.watchMu.Unlock()
		watch := v.watches[owner]
		return backend.captures.Load() >= 2 && watch != nil && watch.frame != nil && watch.frame.capturedAt.After(first.capturedAt)
	})
	v.watchMu.Lock()
	second := *v.watches[owner].frame
	v.watchMu.Unlock()
	if first.hash != second.hash || first.data != second.data || !second.capturedAt.After(first.capturedAt) {
		t.Fatalf("unchanged frame was not freshness-updated with encoded payload reuse: first=%s second=%s", first.hash, second.hash)
	}
	latest, err := v.screenGetLatest(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if latest.(map[string]any)["structuredContent"].(map[string]any)["source"] != "watch" {
		t.Fatalf("get_latest did not return watcher frame: %v", latest)
	}

	blocked.Store(true)
	waitForW12(t, time.Second, func() bool {
		v.watchMu.Lock()
		defer v.watchMu.Unlock()
		_, exists := v.watches[owner]
		return !exists && v.frame == nil
	})
	close(sessionDone)
}

func TestW12WatcherDefaultCadenceAndSessionCancellation(t *testing.T) {
	backend := &w12WatchBackend{}
	v := &visionRuntime{
		backend: backend, calls: make(chan struct{}, 1), watches: make(map[desktopActor]*desktopWatch),
		blocked: func() bool { return false },
	}
	sessionDone := make(chan struct{})
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{
		DeviceID: "fixture-device", Actor: "fixture-owner", ComputerUse: true, SessionDone: sessionDone,
	})
	result, err := v.screenWatchChanges(ctx, map[string]any{"enabled": true, "format": "png"})
	if err != nil {
		t.Fatal(err)
	}
	meta := result.(map[string]any)["structuredContent"].(map[string]any)
	if meta["interval_ms"] != 3000 {
		t.Fatalf("default watcher cadence=%v want 3000", meta["interval_ms"])
	}
	owner, _ := desktopScope(ctx)
	close(sessionDone)
	waitForW12(t, time.Second, func() bool {
		v.watchMu.Lock()
		defer v.watchMu.Unlock()
		_, exists := v.watches[owner]
		return !exists && v.frame == nil
	})
}

func TestW12FullDisplayLocalizationDoesNotDisableScopedRegionMasking(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{DeviceID: "fixture-device", Actor: "owner", ComputerUse: true})
	full, err := v.screenCapture(ctx, map[string]any{"format": "png", "max_edge": 512})
	if err != nil {
		t.Fatal(err)
	}
	if f.captures != 1 || f.masked != 0 || full.(map[string]any)["structuredContent"].(map[string]any)["source"] != "fresh-full" {
		t.Fatalf("full localization did not use authorized display capture: raw=%d masked=%d", f.captures, f.masked)
	}
	if _, err := v.screenCaptureRegion(ctx, map[string]any{"x": 0, "y": 0, "width": 80, "height": 60, "format": "png"}); err != nil {
		t.Fatal(err)
	}
	if f.masked != 1 {
		t.Fatalf("scoped region stopped masking after full localization: masked=%d", f.masked)
	}
}

func TestW12TypedOSCaptureReasons(t *testing.T) {
	if got := desktopScopeCode(errors.Join(computer.ErrUnavailable, computer.ErrProtectedSurface), "FAILED"); got != "PROTECTED_SURFACE" {
		t.Fatalf("protected surface code=%q", got)
	}
	if got := desktopScopeCode(errors.Join(computer.ErrUnavailable, computer.ErrConsentRequired), "FAILED"); got != "CONSENT_REQUIRED" {
		t.Fatalf("consent code=%q", got)
	}
	if got := desktopScopeCode(computer.ErrCaptureInvalid, "FAILED"); got != "CAPTURE_INVALID" {
		t.Fatalf("capture invalid code=%q", got)
	}
}
