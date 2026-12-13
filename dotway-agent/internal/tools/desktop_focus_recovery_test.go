package tools

import (
	"context"
	"fmt"
	"image"
	"testing"

	"dotway.dev/agent/internal/computer"
)

// stolenFocus replays the 2026-12-10 GPT Excel run: another application
// (the browser that hosts the chat) takes the foreground between two actions.
type stolenFocus struct {
	*scopedFixture
	excel, foreign computer.Window
	stealAlways    bool // foreground returns to the foreign window after every activation
	activations    int
	captureErrs    int
	// stealAfterCheck switches the foreground to the foreign window right
	// after the post-input focus check of the first key (a late pop-up).
	stealAfterCheck bool
	checked         bool
}

func (f *stolenFocus) ActiveWindow(ctx context.Context) (computer.Window, error) {
	w, err := f.scopedFixture.ActiveWindow(ctx)
	if f.stealAfterCheck && f.keys == 1 && !f.checked {
		f.checked = true
		f.window = f.foreign
	}
	return w, err
}

func (f *stolenFocus) ActivateScoped(_ context.Context, target computer.AppTarget, allow func(computer.Window) error) (computer.Window, error) {
	if target.WindowID != f.excel.WindowID {
		return computer.Window{}, computer.ErrAppNotFound
	}
	if err := allow(f.excel); err != nil {
		return computer.Window{}, err
	}
	f.activations++
	f.window = f.excel
	if f.stealAlways {
		defer func() { f.window = f.foreign }()
	}
	return f.excel, nil
}

func (f *stolenFocus) CaptureScoped(ctx context.Context, rect image.Rectangle, allow func(computer.Window) bool) (image.Image, error) {
	if f.captureErrs > 0 {
		f.captureErrs--
		return nil, fmt.Errorf("%w: window stack changed during scoped capture; observe again", computer.ErrWindowChanging)
	}
	return f.scopedFixture.CaptureScoped(ctx, rect, allow)
}

func newStolenFocus(t *testing.T) (*visionRuntime, *stolenFocus) {
	t.Helper()
	_, fixture, _ := newScopedFixture()
	excel := fixture.window
	excel.RootOwnerID = excel.WindowID
	fixture.window = excel
	fixture.hit = excel
	f := &stolenFocus{scopedFixture: fixture, excel: excel, foreign: computer.Window{
		Title: "Claude web Excel QA", Bounds: excel.Bounds, Controllable: true, PID: 1792,
		WindowID: "33333333333333333333333333333333", RootOwnerID: "33333333333333333333333333333333",
		ScopeID: "cccccccccccccccccccccccccccccccc", ProcessName: "ego.exe"}}
	return &visionRuntime{backend: f, scopes: deviceGrant{}}, f
}

func saveBatch() map[string]any {
	args := v2Args(map[string]any{"type": "key", "keys": "ctrl+home"}, map[string]any{"type": "key", "keys": "f12"})
	args["settle"] = noSettle
	return args
}

// observeExcel records this actor's latest frame of the Excel window.
func observeExcel(t *testing.T, v *visionRuntime) {
	t.Helper()
	if _, state, _ := runV2(t, v, v2Args(map[string]any{"type": "observe", "mode": "window", "max_edge": 300})); state["status"] != "ready" {
		t.Fatalf("observe: %#v", state)
	}
}

func pinned(args map[string]any, scope string) map[string]any {
	args["expected_scope"] = scope
	return args
}

// Batch start: the caller pins Excel, but the browser is in front.
func TestDesktopUseV2RecoversPinnedWindowAtBatchStart(t *testing.T) {
	v, f := newStolenFocus(t)
	observeExcel(t, v)
	f.window = f.foreign
	_, state, receipts := runV2(t, v, pinned(saveBatch(), f.excel.ScopeID))
	if state["status"] != "ready" || f.keys != 2 || f.activations != 1 || receipts[0]["focus_recovered"] != 1 {
		t.Fatalf("expected one safe recovery, then both keys in Excel: keys=%d activations=%d %#v", f.keys, f.activations, state)
	}
	if was, _ := receipts[0]["focus_was"].(map[string]any); was["title"] != nil {
		t.Fatalf("foreign window title leaked into the receipt: %#v", was)
	}
	if state["effect_dispatched"] != true || state["retryable"] != false {
		t.Fatalf("re-activation is an effect: %#v", state)
	}
}

// Without a pinned scope or window the Agent cannot know the intent: no recovery.
func TestDesktopUseV2NoRecoveryWithoutPinnedWindow(t *testing.T) {
	v, f := newStolenFocus(t)
	observeExcel(t, v)
	f.window = f.foreign
	f.foreign.Controllable = true
	args := saveBatch()
	args["expected_scope"] = f.excel.ScopeID
	delete(args, "expected_scope")
	runV2(t, v, args)
	if f.activations != 0 {
		t.Fatalf("unpinned batch re-activated a window: %d", f.activations)
	}
}

func TestDesktopUseV2NeverBypassesModalOwnedByBatchWindow(t *testing.T) {
	v, f := newStolenFocus(t)
	observeExcel(t, v)
	f.foreign.RootOwnerID = f.excel.WindowID // e.g. a save dialog hosted by another process
	f.window = f.foreign
	_, state, _ := runV2(t, v, pinned(saveBatch(), f.excel.ScopeID))
	if state["code"] != "FOCUS_CHANGED" || f.keys != 0 || f.activations != 0 {
		t.Fatalf("a modal owned by the batch window must stop the batch: %#v", state)
	}
}

func TestDesktopUseV2RecoveryFailsClosedWhenFocusSnapsBack(t *testing.T) {
	v, f := newStolenFocus(t)
	observeExcel(t, v)
	f.stealAlways = true
	f.window = f.foreign
	_, state, _ := runV2(t, v, pinned(saveBatch(), f.excel.ScopeID))
	if state["code"] != "FOCUS_CHANGED" || f.keys != 0 || f.activations != 1 {
		t.Fatalf("unconfirmed recovery must not dispatch: keys=%d activations=%d %#v", f.keys, f.activations, state)
	}
}

// Mid-batch: the browser pops up just after the first key's focus check,
// before the second key is dispatched.
func TestDesktopUseV2RecoversBeforeNextInputMidBatch(t *testing.T) {
	v, f := newStolenFocus(t)
	f.stealAfterCheck = true
	_, state, receipts := runV2(t, v, saveBatch())
	if state["status"] != "ready" || f.keys != 2 || f.activations != 1 || receipts[1]["focus_recovered"] != 1 {
		t.Fatalf("expected recovery before the second key: keys=%d activations=%d %#v", f.keys, f.activations, state)
	}
}

func TestDesktopUseV2FinalObservationRetriesChangingWindow(t *testing.T) {
	v, f := newStolenFocus(t)
	f.captureErrs = 2
	args := v2Args(map[string]any{"type": "key", "keys": "enter"})
	args["settle"] = noSettle
	args["observe"] = map[string]any{"mode": "window", "max_edge": 300}
	_, state, _ := runV2(t, v, args)
	if state["observation_error"] != nil || state["image_width"] != 300 {
		t.Fatalf("final observation should retry a changing window: %#v", state)
	}
}
