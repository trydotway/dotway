package tools

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
)

// Computer Use UX report 2026-12-20, issue 1: the contract-2 validator must
// explain itself in the terms a caller can act on.
func TestDesktopUseV2WaitPointsToWaitFor(t *testing.T) {
	err := validateV2Action(map[string]any{"type": "wait", "expect_title": "Brave"})
	if err == nil || !strings.Contains(err.Error(), `"wait_for"`) || !strings.Contains(err.Error(), "title_contains") {
		t.Fatalf("wait error should name wait_for with title_contains: %v", err)
	}
}

func TestDesktopUseV2UnknownTypeListsEveryContract2Action(t *testing.T) {
	err := validateV2Action(map[string]any{"type": "hover"})
	if err == nil {
		t.Fatal("unknown type accepted")
	}
	for kind := range v2Fields {
		if !strings.Contains(err.Error(), kind) {
			t.Fatalf("accepted type %q missing from %q", kind, err)
		}
	}
}

func TestDesktopUseV2PerActionScopePin(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	if err := validateV2Action(map[string]any{"type": "type", "text": "x", "scope_id": f.window.ScopeID}); err != nil {
		t.Fatalf("valid per-action scope rejected: %v", err)
	}
	if err := validateV2Action(map[string]any{"type": "type", "text": "x", "scope_id": "short"}); err == nil {
		t.Fatal("short per-action scope accepted")
	}
	_, state, _ := runV2(t, v, v2Args(map[string]any{"type": "type", "text": "x", "scope_id": f.window.ScopeID}))
	if state["status"] != "ready" || strings.Join(f.events, ",") != "type:x" {
		t.Fatalf("matching action scope did not dispatch: events=%v state=%#v", f.events, state)
	}
	f.events = nil
	_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "key", "keys": "enter", "scope_id": strings.Repeat("b", 32)}))
	if state["code"] != "SCOPE_CHANGED" || receipts[0]["input_dispatched"] != false || len(f.events) != 0 {
		t.Fatalf("mismatched action scope was not blocked before send: events=%v state=%#v receipt=%#v", f.events, state, receipts[0])
	}
}

func TestDesktopUseV2BooleanConditionsExplainTheirForm(t *testing.T) {
	for _, k := range []string{"window_change", "region_stable"} {
		_, _, err := parseCondition(map[string]any{k: map[string]any{}}, true)
		if err == nil || !strings.Contains(err.Error(), `{"`+k+`": true}`) {
			t.Fatalf("%s error should show the boolean form: %v", k, err)
		}
		if kind, value, err := parseCondition(map[string]any{k: true}, true); err != nil || kind != k || value != true {
			t.Fatalf("%s true rejected: %v", k, err)
		}
	}
	_, _, err := parseCondition(map[string]any{"region_stable": map[string]any{"rect": map[string]any{"x": 0, "y": 0, "width": 9, "height": 9}}}, true)
	if err == nil || !strings.Contains(err.Error(), "no rect") || !strings.Contains(err.Error(), "region_change") {
		t.Fatalf("region_stable with a rect should point to region_change: %v", err)
	}
}

// Issue 2: an observation taken inside the batch stays usable for image
// coordinates after the batch's own later input in the same window.
func TestDesktopUseV2CarriesInBatchObservationAfterOwnInput(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	_, state, receipts := runV2(t, v, v2Args(
		map[string]any{"type": "key", "keys": "ctrl+home"},
		map[string]any{"type": "observe", "mode": "window", "max_edge": 300},
		map[string]any{"type": "key", "keys": "escape"},
		map[string]any{"type": "click", "x": 10, "y": 20, "space": "image"},
	))
	if state["status"] != "ready" || f.clicks != 1 || receipts[3]["frame_carried"] != true {
		t.Fatalf("click should use the in-batch observation: clicks=%d %#v", f.clicks, state)
	}
}

func TestDesktopUseV2StaleFrameNamesBothWaysForward(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	runV2(t, v, v2Args(map[string]any{"type": "observe", "mode": "window", "max_edge": 300}))
	runV2(t, v, v2Args(map[string]any{"type": "key", "keys": "ctrl+home"}))
	_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "click", "x": 10, "y": 20, "space": "image"}))
	msg, _ := receipts[0]["message"].(string)
	if state["code"] != "STALE_FRAME" || f.clicks != 0 || !strings.Contains(msg, "observe") || !strings.Contains(msg, "space screen") {
		t.Fatalf("stale frame must stay blocked and explain itself: %q %#v", msg, state)
	}
}

// Issue 3: activate by name with no open window explains the next step.
func TestDesktopUseV2ActivateNotFoundPointsToListWindows(t *testing.T) {
	f := newV2Fixture()
	f.activateErr = computer.ErrAppNotFound
	_, state, receipts := runV2(t, &visionRuntime{backend: f}, v2Args(map[string]any{"type": "activate", "app": "Brave"}))
	if state["code"] != "APP_NOT_FOUND" || !strings.Contains(fmt.Sprint(receipts[0]["hint"]), "list_windows") {
		t.Fatalf("APP_NOT_FOUND should point to list_windows: %#v", receipts[0])
	}
}

func TestDesktopUseV2ScopedActivateNotFoundPointsToListWindows(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	backend := &notFoundScoped{scopedFixture: f}
	v.backend = backend
	_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "activate", "app": "Brave"}))
	if state["code"] != "APP_NOT_FOUND" || !strings.Contains(fmt.Sprint(receipts[0]["hint"]), "window_id") {
		t.Fatalf("scoped APP_NOT_FOUND should point to window_id: %#v", receipts[0])
	}
}

type notFoundScoped struct{ *scopedFixture }

func (*notFoundScoped) ActivateScoped(context.Context, computer.AppTarget, func(computer.Window) error) (computer.Window, error) {
	return computer.Window{}, computer.ErrAppNotFound
}

// Issue 4: list_windows reports activatable windows without sending input.
type listingFixture struct {
	*v2Fixture
	windows []computer.Window
}

func (f *listingFixture) ListWindows(context.Context) ([]computer.Window, error) {
	return f.windows, nil
}

type scopedListing struct {
	*scopedFixture
	windows []computer.Window
}

func (f *scopedListing) ListWindows(context.Context) ([]computer.Window, error) {
	return f.windows, nil
}

func TestDesktopUseV2ListWindowsReportsWindowIDs(t *testing.T) {
	f := newV2Fixture()
	other := computer.Window{Title: "New Tab - Brave", Bounds: computer.Bounds{Width: 800, Height: 600},
		WindowID: strings.Repeat("2", 32), ScopeID: strings.Repeat("b", 32), ProcessName: "brave.exe", PID: 77}
	lf := &listingFixture{v2Fixture: f, windows: []computer.Window{f.window, other}}
	_, state, receipts := runV2(t, &visionRuntime{backend: lf}, v2Args(map[string]any{"type": "list_windows"}))
	list, _ := receipts[0]["windows"].([]map[string]any)
	if state["status"] != "ready" || len(list) != 2 || receipts[0]["input_dispatched"] != false || len(f.events) != 0 {
		t.Fatalf("list_windows failed or sent input: events=%v %#v", f.events, state)
	}
	if list[0]["foreground"] != true || list[1]["foreground"] != false || list[1]["window_id"] != other.WindowID ||
		list[1]["title"] != other.Title || list[1]["pid"] != 77 || list[1]["process_name"] != "brave.exe" {
		t.Fatalf("window entries = %#v", list)
	}
}

func TestDesktopUseV2ListWindowsHidesOutOfScopeWindows(t *testing.T) {
	v, f, grants := newScopedFixture()
	// The foreground (another app) is out of scope; list_windows still runs.
	granted := computer.Window{Title: "New Tab - Brave", Bounds: computer.Bounds{Width: 800, Height: 600}, Controllable: true,
		WindowID: strings.Repeat("2", 32), ScopeID: strings.Repeat("b", 32), ProcessName: "brave.exe", PID: 77}
	grants.granted[granted.ScopeID] = true
	v.backend = &scopedListing{scopedFixture: f, windows: []computer.Window{f.window, granted}}
	_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "list_windows"}))
	list, _ := receipts[0]["windows"].([]map[string]any)
	if state["status"] != "ready" || len(list) != 1 || list[0]["window_id"] != granted.WindowID || receipts[0]["hidden_windows"] != 1 {
		t.Fatalf("scoped list_windows = %#v", state)
	}
	if strings.Contains(fmt.Sprint(receipts[0]), f.window.Title) {
		t.Fatalf("an out-of-scope title leaked: %#v", receipts[0])
	}
}

func TestDesktopUseV2ListWindowsUnavailableWithoutLister(t *testing.T) {
	f := newV2Fixture()
	_, state, receipts := runV2(t, &visionRuntime{backend: f}, v2Args(map[string]any{"type": "list_windows"}))
	if state["code"] != "UNAVAILABLE" || receipts[0]["phase"] != phaseBlocked || state["retryable"] != true {
		t.Fatalf("missing lister should block cleanly: %#v", state)
	}
}

// Issue 5: short drags are measured and flagged; a drag that changes nothing
// on screen is not reported as a quiet success.
func TestDesktopUseV2MarksShortAndUnchangedDrag(t *testing.T) {
	f := newV2Fixture()
	f.window.RootOwnerID = f.window.WindowID
	_, state, receipts := runV2(t, &visionRuntime{backend: f}, typingBatch(
		map[string]any{"type": "drag", "from": []any{100, 100}, "to": []any{110, 110}},
	))
	summary, _ := state["summary"].(string)
	if receipts[0]["input_dispatched"] != true || receipts[0]["drag_distance_px"] != 14 || receipts[0]["short_drag"] != true ||
		receipts[0]["frame_unchanged_after_input"] != true || !strings.Contains(summary, "short drag") || !strings.Contains(summary, "unchanged after drag") {
		t.Fatalf("short drag not reported: %q %#v", summary, receipts[0])
	}
	g := newV2Fixture()
	g.window.RootOwnerID = g.window.WindowID
	repaintOnType(g)
	_, state, receipts = runV2(t, &visionRuntime{backend: g}, typingBatch(
		map[string]any{"type": "drag", "from": []any{100, 100}, "to": []any{140, 100}},
	))
	if receipts[0]["drag_distance_px"] != 40 || receipts[0]["short_drag"] != nil || strings.Contains(state["summary"].(string), "short drag") {
		t.Fatalf("long drag flagged as short: %#v", receipts[0])
	}
}

// A native taskbar foreground must not strand the caller outside its app.
// Only a verified shell surface or an elevated program is eligible; target grants and explicit
// caller pins still apply before any activation effect.
func TestDesktopUseV2ActivateFromVerifiedShell(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		shell, elevated, granted, pinned bool
		want                             string
	}{
		{"granted target", true, false, true, false, "ready"},
		{"ungranted target", true, false, false, false, "SCOPE_DENIED"},
		{"protected foreground", false, false, true, false, "UNCONTROLLABLE_WINDOW"},
		{"pinned shell cannot redirect", true, false, true, true, "UNCONTROLLABLE_WINDOW"},
		{"elevated foreground", false, true, true, false, "ready"},
		{"ungranted target behind elevated", false, true, false, false, "SCOPE_DENIED"},
		{"pinned elevated cannot redirect", false, true, true, true, "UNCONTROLLABLE_WINDOW"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, f, grants := newScopedFixture()
			target := f.window
			f.activateWin = target
			f.window = computer.Window{Title: "", Bounds: target.Bounds,
				ScopeID: strings.Repeat("c", 32), WindowID: strings.Repeat("d", 32),
				ShellSurface: tc.shell, Elevated: tc.elevated}
			grants.granted[target.ScopeID] = tc.granted
			args := v2Args(map[string]any{"type": "activate", "window_id": target.WindowID})
			if tc.pinned {
				args["expected_scope"] = f.window.ScopeID
			}
			_, state, receipts := runV2(t, v, args)
			if tc.want == "ready" {
				if state["status"] != "ready" || len(f.events) != 1 || receipts[0]["effect_dispatched"] != true {
					t.Fatalf("authorized target was not activated: %#v", state)
				}
			} else if state["code"] != tc.want || len(f.events) != 0 {
				t.Fatalf("blocked case dispatched or returned wrong code: %#v", state)
			}
		})
	}
}

func TestDesktopUseV2ListWindowsFromVerifiedShell(t *testing.T) {
	v, f, grants := newScopedFixture()
	target := f.window
	grants.granted[target.ScopeID] = true
	f.window = computer.Window{Bounds: target.Bounds, ShellSurface: true}
	v.backend = &scopedListing{scopedFixture: f, windows: []computer.Window{target, f.window}}
	_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "list_windows"}))
	list, _ := receipts[0]["windows"].([]map[string]any)
	if state["status"] != "ready" || len(list) != 1 || list[0]["window_id"] != target.WindowID || len(f.events) != 0 {
		t.Fatalf("shell must remain hidden while authorized windows can be listed: %#v", state)
	}
}

// A bare observe must not silently widen an explicitly bounded request ROI.
// Explicit per-action settings and legacy final-observation suppression keep
// their established meaning.
func TestDesktopUseV2BareObserveHonorsRequestROI(t *testing.T) {
	v, f, g := newScopedFixture()
	g.granted[f.window.ScopeID] = true
	action := map[string]any{"type": "observe"}
	args := v2Args(action, map[string]any{"type": "click", "space": "image", "x": 10, "y": 20})
	args["observe"] = map[string]any{"mode": "region", "region": map[string]any{"x": 40, "y": 30, "width": 240, "height": 180}, "max_edge": 160, "format": "png"}
	_, state, receipts := runV2(t, v, args)
	obs, _ := state["observation"].(map[string]any)
	if state["status"] != "ready" || obs["mode"] != "region" || obs["mime"] != "image/png" || state["image_width"] != 160 || state["image_height"] != 120 {
		t.Fatalf("request ROI was widened or re-encoded: %#v", state)
	}
	if len(f.hitPoints) == 0 || f.hitPoints[0].X != 55 || f.hitPoints[0].Y != 60 {
		t.Fatalf("image point did not use inherited ROI mapping: %v", f.hitPoints)
	}
	if receipts[0]["observation_mode"] != "region" || len(action) != 1 {
		t.Fatalf("ROI receipt or caller action mutated: %v %v", receipts[0], action)
	}
}

func TestDesktopUseV2ExplicitObserveAndNoneRemainCompatible(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		v, f, g := newScopedFixture()
		g.granted[f.window.ScopeID] = true
		action := map[string]any{"type": "observe"}
		args := v2Args(action)
		if explicit {
			action["mode"] = "window"
			args["observe"] = map[string]any{"mode": "region", "region": map[string]any{"x": 40, "y": 30, "width": 240, "height": 180}}
		}
		_, state, _ := runV2(t, v, args)
		obs, _ := state["observation"].(map[string]any)
		if state["status"] != "ready" || obs["mode"] != "window" {
			t.Fatalf("explicit action or final none changed: explicit=%v %#v", explicit, state)
		}
	}
}
