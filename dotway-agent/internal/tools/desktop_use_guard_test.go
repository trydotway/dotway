package tools

import (
	"context"
	"errors"
	"image"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

type guardedDesktopFixture struct {
	desktopUseFixture
	window             computer.Window
	displays           []computer.Display
	lastRegion         image.Rectangle
	clicks, types      int
	clickErr, typeErr  error
	onClick, onCapture func()
	captureFinished    time.Time
}

func newGuardedDesktopFixture() *guardedDesktopFixture {
	return &guardedDesktopFixture{
		desktopUseFixture: desktopUseFixture{desktopFixture: desktopFixture{available: true}},
		window:            computer.Window{Title: "fixture", Bounds: computer.Bounds{Width: 30, Height: 20}},
	}
}
func (f *guardedDesktopFixture) ActiveWindow(context.Context) (computer.Window, error) {
	return f.window, nil
}
func (f *guardedDesktopFixture) Displays(context.Context) ([]computer.Display, error) {
	return f.displays, nil
}
func (f *guardedDesktopFixture) Click(context.Context, image.Point, string, bool) error {
	f.clicks++
	if f.onClick != nil {
		f.onClick()
	}
	return f.clickErr
}
func (f *guardedDesktopFixture) Type(context.Context, string, time.Duration) error {
	f.types++
	return f.typeErr
}
func (f *guardedDesktopFixture) Capture(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	if region != nil {
		f.lastRegion = *region
	}
	im, err := f.desktopFixture.Capture(ctx, region)
	if f.onCapture != nil {
		f.onCapture()
	}
	f.captureFinished = time.Now()
	return im, err
}
func desktopUseState(t *testing.T, v *visionRuntime, ctx context.Context, args map[string]any) (map[string]any, map[string]any) {
	t.Helper()
	result, err := v.desktopUse(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	response := result.(map[string]any)
	return response, response["structuredContent"].(map[string]any)
}
func clickAction() map[string]any { return map[string]any{"type": "click", "x": 1, "y": 2} }
func typeAction() map[string]any  { return map[string]any{"type": "type", "text": "fixture"} }

func TestDesktopUseObserveClipsWindowFrameOutsideDesktop(t *testing.T) {
	f := newGuardedDesktopFixture()
	f.window = computer.Window{
		Title:  "maximized",
		Bounds: computer.Bounds{X: -9, Y: -9, Width: 48, Height: 38},
	}
	f.displays = []computer.Display{{
		Bounds:  computer.Bounds{X: 0, Y: 0, Width: 30, Height: 20},
		Primary: true,
	}}
	v := &visionRuntime{backend: f}
	response, state := desktopUseState(t, v, t.Context(), map[string]any{
		"actions": []any{map[string]any{"type": "observe"}},
	})
	if response["isError"] == true || state["status"] != "ready" || state["completed"] != 1 {
		t.Fatalf("clipped observe failed: %#v", response)
	}
	if f.lastRegion != image.Rect(0, 0, 30, 20) {
		t.Fatalf("capture region=%v want=%v", f.lastRegion, image.Rect(0, 0, 30, 20))
	}
	if state["image_width"] != 30 || state["image_height"] != 20 {
		t.Fatalf("capture dimensions=%v x %v", state["image_width"], state["image_height"])
	}
	if got := state["window"].(computer.Window); got.Bounds != f.window.Bounds {
		t.Fatalf("focus identity bounds changed: got=%+v want=%+v", got.Bounds, f.window.Bounds)
	}
}

func TestDesktopUseStopsBeforeInputOnFocusDrift(t *testing.T) {
	f := newGuardedDesktopFixture()
	f.onClick = func() { f.window.Title = "other application" }
	v := &visionRuntime{backend: f}
	response, state := desktopUseState(t, v, t.Context(), map[string]any{"actions": []any{
		map[string]any{"type": "wait", "expect_title": "fixture"}, clickAction(), typeAction(), map[string]any{"type": "observe"},
	}})
	receipts := state["receipts"].([]map[string]any)
	if response["isError"] != true || state["status"] != "focus_changed" || state["completed"] != 2 || state["failed_action"] != 3 ||
		f.clicks != 1 || f.types != 0 || f.captures != 0 || receipts[1]["status"] != "dispatched" || receipts[3]["status"] != "skipped" {
		t.Fatalf("focus drift was not stopped: response=%#v, clicks=%d types=%d captures=%d", response, f.clicks, f.types, f.captures)
	}
}

func TestDesktopUseExpectedStateRejectsBeforeEffects(t *testing.T) {
	f := newGuardedDesktopFixture()
	v := &visionRuntime{backend: f, epoch: 3}
	for _, args := range []map[string]any{
		{"actions": []any{clickAction()}, "expected_epoch": 2},
		{"actions": []any{clickAction()}, "expected_window": map[string]any{"title": "stale", "x": 0, "y": 0, "width": 30, "height": 20}},
	} {
		response, state := desktopUseState(t, v, t.Context(), args)
		if response["isError"] != true || state["completed"] != 0 || f.clicks != 0 || f.captures != 0 {
			t.Fatalf("stale precondition allowed input: %#v", response)
		}
	}
	response, state := desktopUseState(t, v, t.Context(), map[string]any{
		"actions": []any{clickAction()}, "expected_epoch": 3,
		"expected_window": map[string]any{"title": "fixture", "x": 0, "y": 0, "width": 30, "height": 20},
	})
	if response["isError"] == true || state["state_epoch"] != uint64(4) || f.clicks != 1 || f.captures != 1 {
		t.Fatalf("matching precondition failed: %#v", response)
	}
}

func TestDesktopUsePreservesAmbiguousMutationReceipt(t *testing.T) {
	f := newGuardedDesktopFixture()
	f.typeErr = errors.New("native dispatch interrupted")
	v := &visionRuntime{backend: f, frame: &desktopFrame{}}
	response, state := desktopUseState(t, v, t.Context(), map[string]any{"actions": []any{clickAction(), typeAction(), clickAction()}})
	receipts := state["receipts"].([]map[string]any)
	if response["isError"] != true || state["status"] != "outcome_unknown" || state["completed"] != 1 || state["retryable"] != false ||
		receipts[0]["status"] != "dispatched" || receipts[1]["status"] != "outcome_unknown" || receipts[2]["status"] != "skipped" ||
		f.clicks != 1 || f.types != 1 || f.captures != 0 || v.frame != nil || v.epoch != 2 {
		t.Fatalf("lost partial effects or replay safety: %#v", response)
	}
}

func TestDesktopUseObserveCapturesCheckpointAndFinalOnce(t *testing.T) {
	f := newGuardedDesktopFixture()
	v := &visionRuntime{backend: f}
	response, state := desktopUseState(t, v, t.Context(), map[string]any{"actions": []any{
		map[string]any{"type": "observe"}, clickAction(), map[string]any{"type": "observe"},
	}})
	receipts := state["receipts"].([]map[string]any)
	if response["isError"] == true || state["status"] != "ready" || f.captures != 2 || receipts[0]["hash"] == nil || receipts[2]["captured_at"] == nil {
		t.Fatalf("observe was not a checkpoint, or final frame duplicated: %#v captures=%d", response, f.captures)
	}
	f.onCapture = func() { f.window.Title = "other application" }
	response, state = desktopUseState(t, v, t.Context(), map[string]any{"actions": []any{map[string]any{"type": "observe"}}})
	if response["isError"] != true || state["status"] != "focus_changed" || len(response["content"].([]any)) != 1 {
		t.Fatalf("focus change during capture leaked an image: %#v", response)
	}
}

func TestDesktopUseCancellationStopsRemainingActions(t *testing.T) {
	f := newGuardedDesktopFixture()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.onClick = cancel
	v := &visionRuntime{backend: f}
	response, state := desktopUseState(t, v, ctx, map[string]any{"actions": []any{clickAction(), typeAction()}})
	if response["isError"] != true || state["status"] != "canceled" || state["completed"] != 1 || f.types != 0 || f.captures != 0 {
		t.Fatalf("cancellation did not stop remaining effects: %#v", response)
	}
}

func TestDesktopFrameInvalidatedAfterAttemptedInput(t *testing.T) {
	f := newGuardedDesktopFixture()
	v := &visionRuntime{backend: f}
	capture := func() map[string]any {
		t.Helper()
		result, err := v.screenGetLatest(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return result.(map[string]any)["structuredContent"].(map[string]any)
	}
	if capture()["source"] != "fresh-full" || capture()["source"] != "cache" {
		t.Fatal("cache fixture")
	}
	if v.frame.capturedAt.After(f.captureFinished) {
		t.Fatal("timestamp was recorded after capture/encoding")
	}
	f.clickErr = errors.New("dispatch may be partial")
	if _, err := v.desktopClick(t.Context(), map[string]any{"x": 1, "y": 2}); err == nil {
		t.Fatal("expected click error")
	}
	if capture()["source"] != "fresh-full" || v.epoch != 1 {
		t.Fatal("failed click retained stale image")
	}
	f.typeErr = errors.New("dispatch may be partial")
	if _, err := v.desktopType(t.Context(), map[string]any{"text": "fixture"}); err == nil {
		t.Fatal("expected type error")
	}
	if capture()["source"] != "fresh-full" || v.epoch != 2 || f.captures != 3 {
		t.Fatal("failed type retained stale image")
	}
}

func TestDesktopUsePrevalidatesUnsupportedDraw(t *testing.T) {
	f := &desktopFixture{available: true}
	v := &visionRuntime{backend: f}
	_, err := v.desktopUse(t.Context(), map[string]any{"actions": []any{clickAction(), map[string]any{"type": "draw", "points": []any{[]any{1, 1}, []any{2, 2}}}}})
	if !errors.Is(err, computer.ErrUnavailable) || v.epoch != 0 {
		t.Fatalf("unsupported batch reached input: %v epoch=%d", err, v.epoch)
	}
}

func TestDesktopUseRejectsSameGeometryWindowIdentityChange(t *testing.T) {
	f := newGuardedDesktopFixture()
	first := "11111111111111111111111111111111"
	second := "22222222222222222222222222222222"
	f.window.WindowID = second
	v := &visionRuntime{backend: f}
	expectation := map[string]any{"title": "fixture", "x": 0, "y": 0, "width": 30, "height": 20, "window_id": first}
	response, state := desktopUseState(t, v, t.Context(), map[string]any{
		"actions": []any{clickAction()}, "expected_window": expectation,
	})
	if response["isError"] != true || state["status"] != "focus_changed" || f.clicks != 0 || v.epoch != 0 {
		t.Fatalf("different identity with identical title/bounds allowed input: %#v", state)
	}
	// Legacy caller: same title/geometry still gets pinned to the first observed ID.
	delete(expectation, "window_id")
	f.window.WindowID = first
	f.onClick = func() { f.window.WindowID = second }
	response, state = desktopUseState(t, v, t.Context(), map[string]any{
		"actions": []any{clickAction(), typeAction()}, "expected_window": expectation,
	})
	if response["isError"] != true || state["status"] != "focus_changed" || state["completed"] != 1 || f.clicks != 1 || f.types != 0 {
		t.Fatalf("legacy expectation failed to pin current window: %#v", state)
	}
}

func TestDesktopUseRejectsPointsOutsideObservedWindow(t *testing.T) {
	f := newGuardedDesktopFixture()
	v := &visionRuntime{backend: f}
	for _, action := range []map[string]any{
		{"type": "click", "x": 30, "y": 2},
		{"type": "click", "x": -1, "y": 2},
		{"type": "draw", "points": []any{[]any{1, 1}, []any{29, 20}}},
	} {
		response, state := desktopUseState(t, v, t.Context(), map[string]any{"actions": []any{action, typeAction()}})
		if response["isError"] != true || state["code"] != "TARGET_OUTSIDE_WINDOW" || state["completed"] != 0 || f.clicks != 0 || f.draws != 0 || f.types != 0 || v.epoch != 0 {
			t.Fatalf("out-of-window action reached input: %#v", state)
		}
	}
}

func TestDesktopUseRejectsInvalidWindowIdentity(t *testing.T) {
	f := newGuardedDesktopFixture()
	v := &visionRuntime{backend: f}
	for _, id := range []any{"", "invalid", "ZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZ", 123} {
		_, err := v.desktopUse(t.Context(), map[string]any{"actions": []any{clickAction()}, "expected_window": map[string]any{
			"title": "fixture", "x": 0, "y": 0, "width": 30, "height": 20, "window_id": id,
		}})
		if err == nil || f.clicks != 0 {
			t.Fatalf("invalid identity accepted: %v", id)
		}
	}
}
