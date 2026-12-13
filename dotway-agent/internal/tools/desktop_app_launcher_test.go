package tools

import (
	"context"
	"testing"

	"dotway.dev/agent/internal/computer"
)

// launcherFixture is a non-Windows style backend: it can resolve and launch
// through desktop metadata but has no Windows AppController.
type launcherFixture struct {
	*guardedDesktopFixture
	identity string
	err      error
	calls    []string
	onLaunch func()
}

func (f *launcherFixture) LaunchApp(_ context.Context, app string) (string, error) {
	f.calls = append(f.calls, app)
	if f.onLaunch != nil {
		f.onLaunch()
	}
	return f.identity, f.err
}

func newLauncherFixture() *launcherFixture {
	g := newGuardedDesktopFixture()
	g.window = computer.Window{Title: "Terminal", Bounds: computer.Bounds{Width: 400, Height: 300},
		WindowID: "55555555555555555555555555555555", ScopeID: "ffffffffffffffffffffffffffffffff"}
	return &launcherFixture{guardedDesktopFixture: g}
}

func TestDesktopUseV2OpenUsesBoundLauncherIdentity(t *testing.T) {
	f := newLauncherFixture()
	f.identity = "abababababababababababababababab"
	f.onLaunch = func() {
		f.window = computer.Window{Title: "Fixture Sheets", Bounds: computer.Bounds{Width: 600, Height: 400},
			WindowID: "66666666666666666666666666666666", ScopeID: f.identity}
	}
	v := &visionRuntime{backend: f}
	response, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "open", "app": "dev.dotway.fixture.sheets", "expect_title": "Fixture Sheets"}))
	if response["isError"] == true || state["status"] != "ready" || len(f.calls) != 1 || f.calls[0] != "dev.dotway.fixture.sheets" ||
		receipts[0]["app_identity"] != f.identity {
		t.Fatalf("bound launch: state=%#v calls=%v", state, f.calls)
	}
}

func TestDesktopUseV2OpenFailsClosedOnUnboundResolution(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{computer.ErrAppAmbiguous, "APP_AMBIGUOUS"},
		{computer.ErrAppUnverifiable, "APP_UNVERIFIABLE"},
		{computer.ErrScopeDenied, "SCOPE_DENIED"},
	} {
		f := newLauncherFixture()
		f.err = tc.err
		v := &visionRuntime{backend: f}
		response, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "open", "app": "Shared Name"}))
		if response["isError"] != true || state["status"] != "blocked" || state["code"] != tc.code ||
			state["retryable"] != true || receipts[0]["input_dispatched"] == true || len(f.calls) != 1 || v.epoch != 0 {
			t.Fatalf("%v: state=%#v calls=%v epoch=%d", tc.err, state, f.calls, v.epoch)
		}
	}
}

func TestDesktopUseV2OpenRefusesForeignScopeWithMatchingTitle(t *testing.T) {
	f := newLauncherFixture()
	f.identity = "abababababababababababababababab"
	f.onLaunch = func() { // a different application shows a window with the expected title
		f.window = computer.Window{Title: "Fixture Sheets", Bounds: computer.Bounds{Width: 600, Height: 400},
			WindowID: "77777777777777777777777777777777", ScopeID: "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"}
	}
	v := &visionRuntime{backend: f}
	args := v2Args(map[string]any{"type": "open", "app": "Fixture Sheets"})
	args["timeout_ms"] = 400
	response, state, _ := runV2(t, v, args)
	// The launch is an effect (not keyboard or pointer input); the run must not
	// be retryable and must not adopt the foreign window.
	if response["isError"] != true || state["status"] != "outcome_unknown" || state["effect_dispatched"] != true ||
		state["retryable"] != false || state["input_dispatched"] != false {
		t.Fatalf("foreign window adopted: %#v", state)
	}
	if ws, _ := state["window_scope"].(map[string]any); ws == nil || ws["in_scope"] == true || ws["title"] != nil {
		t.Fatalf("foreign window reported in scope: %#v", ws)
	}
}
