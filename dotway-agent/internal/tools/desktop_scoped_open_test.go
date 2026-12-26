package tools

import (
	"context"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
)

// notRunningApp replays the Windows test host 2026-12-09: Excel is not running and the
// scoped launcher cannot resolve it. That is APP_NOT_FOUND; nothing asks the
// user for a local approval any more.
type notRunningApp struct {
	*scopedFixture
	openErr error
}

func (notRunningApp) ActivateScoped(context.Context, computer.AppTarget, func(computer.Window) error) (computer.Window, error) {
	return computer.Window{}, computer.ErrAppNotFound
}

func (f notRunningApp) OpenScoped(context.Context, string, func(string) bool) (string, error) {
	return "", f.openErr
}

func TestDesktopUseV2ScopedOpenUnresolvedAppIsNotFound(t *testing.T) {
	_, fixture, _ := newScopedFixture()
	v := &visionRuntime{backend: notRunningApp{scopedFixture: fixture, openErr: computer.ErrAppNotFound}, scopes: deviceGrant{}}
	_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "open", "app": "Excel"}))
	if receipts[0]["code"] != "APP_NOT_FOUND" || receipts[0]["effect_dispatched"] != false {
		t.Fatalf("unresolved app must be APP_NOT_FOUND before any effect: %#v", receipts[0])
	}
	if msg, _ := receipts[0]["message"].(string); strings.Contains(strings.ToLower(msg), "approve") {
		t.Fatalf("receipt still asks for a local approval: %q (%#v)", msg, state)
	}
}

func TestScopeDeniedMessageDoesNotAskForLocalApproval(t *testing.T) {
	if strings.Contains(strings.ToLower(computer.ErrScopeDenied.Error()), "approve") {
		t.Fatalf("SCOPE_DENIED still refers to the removed local approval: %v", computer.ErrScopeDenied)
	}
}

func TestDesktopUseV2UnexpectedFieldListsAllowedFields(t *testing.T) {
	err := validateV2Action(map[string]any{"type": "wait_for", "condition": map[string]any{"title_contains": "Excel"}, "settle": map[string]any{"timeout_ms": 100}})
	if err == nil || !strings.Contains(err.Error(), `unexpected field "settle" for wait_for`) || !strings.Contains(err.Error(), "allowed fields: ") ||
		!strings.Contains(err.Error(), "condition") {
		t.Fatalf("error should name the action and its allowed fields: %v", err)
	}
}

type emptyDesktopOpen struct {
	*scopedFixture
	app      computer.Window
	launched bool
}

func (f *emptyDesktopOpen) ActiveWindow(context.Context) (computer.Window, error) {
	if !f.launched {
		return computer.Window{}, computer.ErrUncontrollableWindow
	}
	return f.app, nil
}

func (f *emptyDesktopOpen) ActivateScoped(_ context.Context, target computer.AppTarget, allow func(computer.Window) error) (computer.Window, error) {
	if !f.launched {
		return computer.Window{}, computer.ErrAppNotFound
	}
	if target.ScopeID != "" && target.ScopeID != f.app.ScopeID {
		return computer.Window{}, computer.ErrAppNotFound
	}
	if target.App != "" {
		return computer.Window{}, computer.ErrAppNotFound
	}
	if err := allow(f.app); err != nil {
		return computer.Window{}, err
	}
	return f.app, nil
}

func (f *emptyDesktopOpen) OpenScoped(_ context.Context, app string, allow func(string) bool) (string, error) {
	if app != "LibreOffice Calc" || !allow(f.app.ScopeID) {
		return "", computer.ErrScopeDenied
	}
	f.launched = true
	f.window = f.app
	return f.app.ScopeID, nil
}

func TestDesktopUseV2ScopedOpenFromEmptyDesktop(t *testing.T) {
	_, fixture, _ := newScopedFixture()
	app := computer.Window{
		Title: "Untitled 1 — LibreOffice Calc", Bounds: computer.Bounds{Width: 800, Height: 600},
		Controllable: true, WindowID: strings.Repeat("7", 32), RootOwnerID: strings.Repeat("7", 32),
		ScopeID: strings.Repeat("8", 32), ProcessName: "soffice.bin", PID: 6200,
	}
	f := &emptyDesktopOpen{scopedFixture: fixture, app: app}
	v := &visionRuntime{backend: f, scopes: deviceGrant{}}
	_, state, receipts := runV2(t, v, v2Args(map[string]any{
		"type": "open", "app": "LibreOffice Calc", "expect_title": "LibreOffice Calc",
	}))
	if state["status"] != "ready" || state["effect_dispatched"] != true || receipts[0]["effect_dispatched"] != true ||
		receipts[0]["input_dispatched"] != false || !f.launched {
		t.Fatalf("empty-desktop open did not launch exactly once: state=%#v receipt=%#v", state, receipts[0])
	}
}

type preEffectAppError struct {
	*scopedFixture
	err error
}

func (f preEffectAppError) ActivateScoped(context.Context, computer.AppTarget, func(computer.Window) error) (computer.Window, error) {
	return computer.Window{}, f.err
}

func TestDesktopUseV2ScopedOpenUnverifiableIsBlockedBeforeEffect(t *testing.T) {
	_, fixture, _ := newScopedFixture()
	v := &visionRuntime{backend: preEffectAppError{scopedFixture: fixture, err: computer.ErrAppUnverifiable}, scopes: deviceGrant{}}
	_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "open", "app": "LibreOffice Calc"}))
	if state["status"] != "blocked" || state["code"] != "APP_UNVERIFIABLE" || state["effect_dispatched"] != false ||
		state["input_dispatched"] != false || receipts[0]["phase"] != phaseBlocked ||
		receipts[0]["effect_dispatched"] != false || receipts[0]["input_dispatched"] != false {
		t.Fatalf("pre-effect resolver failure was not blocked: state=%#v receipt=%#v", state, receipts[0])
	}
}

// packagedApp is Calculator on Windows 11: no executable by that name.
type packagedApp struct {
	notRunningApp
	app      computer.Window
	open     bool
	err      error
	launches int
}

func (f *packagedApp) OpenPackaged(_ context.Context, app string, launch bool, authorize func(computer.Window) error) (computer.Window, bool, error) {
	launched := false
	switch {
	case app != "Calculator":
		return computer.Window{}, false, computer.ErrAppNotFound
	case !f.open && !launch:
		return computer.Window{}, false, computer.ErrAppNotFound
	case !f.open:
		f.launches++
		f.open, launched = true, true
	}
	if f.err != nil {
		return computer.Window{}, launched, f.err
	}
	f.window = f.app
	return f.app, launched, authorize(f.app)
}

func TestDesktopUseV2OpensPackagedApps(t *testing.T) {
	_, fixture, _ := newScopedFixture()
	id := strings.Repeat("7", 32)
	f := &packagedApp{notRunningApp: notRunningApp{scopedFixture: fixture, openErr: computer.ErrAppNotFound}, app: computer.Window{
		Title: "Calculator", Bounds: computer.Bounds{Width: 400, Height: 600}, Controllable: true,
		WindowID: id, RootOwnerID: id, ScopeID: strings.Repeat("8", 32), ProcessName: "ApplicationFrameHost.exe", PID: 6200,
	}}
	v := &visionRuntime{backend: f, scopes: deviceGrant{}}
	run := func(kind, app string) (map[string]any, map[string]any) {
		_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": kind, "app": app}))
		return state, receipts[0]
	}
	if state, r := run("activate", "Calculator"); r["code"] != "APP_NOT_FOUND" || state["effect_dispatched"] != false || f.launches != 0 {
		t.Fatalf("activate must not launch: %#v", r)
	}
	if state, r := run("open", "Calculator"); state["status"] != "ready" || r["effect_dispatched"] != true || r["activated_existing"] != nil || f.launches != 1 {
		t.Fatalf("open: %#v %#v", state, r)
	}
	if state, r := run("open", "Calculator"); state["status"] != "ready" || r["activated_existing"] != true || f.launches != 1 {
		t.Fatalf("open again: %#v %#v", state, r)
	}
	if state, r := run("activate", "Calculator"); state["status"] != "ready" || f.launches != 1 {
		t.Fatalf("activate: %#v %#v", state, r)
	}
	if _, r := run("open", "Nothing"); r["code"] != "APP_NOT_FOUND" || r["effect_dispatched"] != false {
		t.Fatalf("unknown app: %#v", r)
	}
	f.open, f.err = false, context.DeadlineExceeded
	if state, r := run("open", "Calculator"); state["status"] != "outcome_unknown" || r["effect_dispatched"] != true || r["code"] != "DEADLINE_EXCEEDED" {
		t.Fatalf("launched without a window: %#v %#v", state, r)
	}
}
