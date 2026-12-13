package tools

import (
	"context"
	"image"
	"testing"

	"dotway.dev/agent/internal/computer"
)

type sequencedWaitFixture struct {
	*scopedFixture
	windows []computer.Window
	calls   int
}

func (f *sequencedWaitFixture) ActiveWindow(context.Context) (computer.Window, error) {
	if len(f.windows) == 0 {
		return f.window, nil
	}
	i := f.calls
	if i >= len(f.windows) {
		i = len(f.windows) - 1
	}
	f.calls++
	f.window = f.windows[i]
	return f.window, nil
}

func TestDesktopWaitForWindowConditionsArePassiveAndScoped(t *testing.T) {
	t.Run("title_contains", func(t *testing.T) {
		v, f, grants := newScopedFixture()
		grants.granted[f.window.ScopeID] = true
		response, state, receipts := runV2(t, v, v2Args(map[string]any{
			"type": "wait_for", "timeout_ms": 250,
			"condition": map[string]any{"title_contains": "book6"},
		}))
		if state["status"] != "ready" || receipts[0]["phase"] != phaseCompleted {
			t.Fatalf("title wait failed: %#v", state)
		}
		if len(f.events) != 0 || f.masked != 0 || receipts[0]["input_dispatched"] != false || receipts[0]["effect_dispatched"] != false {
			t.Fatalf("title wait was not passive: %#v", response)
		}
	})

	t.Run("window_in_scope", func(t *testing.T) {
		v, f, grants := newScopedFixture()
		grants.granted[f.window.ScopeID] = true
		response, state, receipts := runV2(t, v, v2Args(map[string]any{
			"type": "wait_for", "timeout_ms": 250,
			"condition": map[string]any{"window_in_scope": true},
		}))
		if state["status"] != "ready" || receipts[0]["phase"] != phaseCompleted {
			t.Fatalf("scope wait failed: %#v", state)
		}
		if len(f.events) != 0 || f.masked != 0 || receipts[0]["input_dispatched"] != false || receipts[0]["effect_dispatched"] != false {
			t.Fatalf("scope wait was not passive: %#v", response)
		}
	})

	t.Run("window_change_same_scope", func(t *testing.T) {
		v, base, grants := newScopedFixture()
		grants.granted[base.window.ScopeID] = true
		next := base.window
		next.WindowID = "22222222222222222222222222222222"
		next.Title = "Create Table"
		f := &sequencedWaitFixture{scopedFixture: base, windows: []computer.Window{base.window, next}}
		v.backend = f
		response, state, receipts := runV2(t, v, v2Args(map[string]any{
			"type": "wait_for", "timeout_ms": 250,
			"condition": map[string]any{"window_change": true},
		}))
		if state["status"] != "ready" || receipts[0]["phase"] != phaseCompleted || f.calls < 2 {
			t.Fatalf("window-change wait failed: state=%#v calls=%d", state, f.calls)
		}
		if len(f.events) != 0 || f.masked != 0 || receipts[0]["input_dispatched"] != false || receipts[0]["effect_dispatched"] != false {
			t.Fatalf("window-change wait was not passive: %#v", response)
		}
	})

	t.Run("window_change_foreign_scope_times_out", func(t *testing.T) {
		v, base, grants := newScopedFixture()
		grants.granted[base.window.ScopeID] = true
		foreign := base.window
		foreign.ScopeID = "33333333333333333333333333333333"
		foreign.WindowID = "44444444444444444444444444444444"
		foreign.Title = "Other Approved App"
		grants.granted[foreign.ScopeID] = true
		f := &sequencedWaitFixture{scopedFixture: base, windows: []computer.Window{base.window, foreign}}
		v.backend = f
		response, state, receipts := runV2(t, v, v2Args(map[string]any{
			"type": "wait_for", "timeout_ms": 120,
			"condition": map[string]any{"window_change": true},
		}))
		if state["code"] != "WAIT_TIMEOUT" || receipts[0]["phase"] != phaseVerifyFail || f.calls < 2 {
			t.Fatalf("foreign-scope window change was accepted: state=%#v receipt=%#v calls=%d", state, receipts[0], f.calls)
		}
		if len(f.events) != 0 || f.masked != 0 || receipts[0]["input_dispatched"] != false || receipts[0]["effect_dispatched"] != false {
			t.Fatalf("foreign-scope wait was not passive: %#v", response)
		}
	})
}

func TestDesktopWaitForRegionStableUsesScopedPixels(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	f.frames = func(int) image.Image { return solid(77) }

	args := v2Args(map[string]any{
		"type": "wait_for", "timeout_ms": 350,
		"condition": map[string]any{"region_stable": true},
	})
	response, state, receipts := runV2(t, v, args)
	if state["status"] != "ready" || receipts[0]["phase"] != phaseCompleted {
		t.Fatalf("region-stable wait failed: %#v", state)
	}
	settle, ok := receipts[0]["settle"].(map[string]any)
	if !ok || settle["settled"] != true {
		t.Fatalf("region-stable wait did not settle: %#v", receipts[0])
	}
	if f.masked < 2 || f.captures != 0 || len(f.events) != 0 ||
		receipts[0]["input_dispatched"] != false || receipts[0]["effect_dispatched"] != false {
		t.Fatalf("region-stable wait did not use passive scoped pixels: masked=%d raw=%d response=%#v", f.masked, f.captures, response)
	}
}
