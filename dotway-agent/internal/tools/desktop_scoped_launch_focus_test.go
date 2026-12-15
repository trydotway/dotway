package tools

import (
	"context"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

// launchedBehind replays the Windows test host 2026-12-09: Excel starts, but Windows keeps
// the foreground on the browser window, so the new Excel window waits behind
// until the Agent activates it.
type launchedBehind struct {
	*scopedFixture
	excel         computer.Window
	launcherScope string
	activated     int
	launchedAt    time.Time
}

func (f *launchedBehind) OpenScoped(context.Context, string, func(string) bool) (string, error) {
	f.launchedAt = time.Now()
	return f.launcherScope, nil
}

func (f *launchedBehind) ActivateScoped(_ context.Context, target computer.AppTarget, allow func(computer.Window) error) (computer.Window, error) {
	if target.App != "Excel" {
		return computer.Window{}, computer.ErrAppNotFound
	}
	if err := allow(f.excel); err != nil {
		return computer.Window{}, err
	}
	f.activated++
	f.window = f.excel
	return f.excel, nil
}

func TestDesktopUseV2ScopedOpenBringsLaunchedWindowForward(t *testing.T) {
	_, fixture, _ := newScopedFixture()
	fixture.window = computer.Window{Title: "Claude web Excel QA", Bounds: computer.Bounds{Width: 600, Height: 400}, Controllable: true,
		WindowID: "33333333333333333333333333333333", ScopeID: "cccccccccccccccccccccccccccccccc", ProcessName: "ego.exe"}
	f := &launchedBehind{scopedFixture: fixture, launcherScope: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		excel: computer.Window{Title: "Excel", Bounds: computer.Bounds{Width: 600, Height: 400},
			Controllable: true, WindowID: "44444444444444444444444444444444", ScopeID: "dddddddddddddddddddddddddddddddd", ProcessName: "EXCEL.EXE"}}
	v := &visionRuntime{backend: f, scopes: deviceGrant{}}
	start := time.Now()
	_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "open", "app": "Excel", "expect_title": "Excel"}))
	if state["status"] != "ready" || receipts[0]["code"] != nil || f.activated == 0 {
		t.Fatalf("launched window was not brought forward: activated=%d receipt=%#v state=%#v", f.activated, receipts[0], state)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("open took %v; it should not wait for the batch deadline", elapsed)
	}
}

type sameScopeModalAfterActivation struct {
	*launchedBehind
	modal  computer.Window
	active bool
}

func (f *sameScopeModalAfterActivation) ActivateScoped(ctx context.Context, target computer.AppTarget, allow func(computer.Window) error) (computer.Window, error) {
	w, err := f.launchedBehind.ActivateScoped(ctx, target, allow)
	if err == nil {
		f.active = true
	}
	return w, err
}

func (f *sameScopeModalAfterActivation) ActiveWindow(context.Context) (computer.Window, error) {
	if f.active {
		return f.modal, nil
	}
	return f.scopedFixture.window, nil
}

func TestDesktopUseV2OpenExpectedTitleRejectsSameScopeModal(t *testing.T) {
	_, fixture, _ := newScopedFixture()
	excel := computer.Window{Title: "Excel", Bounds: computer.Bounds{Width: 600, Height: 400}, Controllable: true,
		WindowID: "55555555555555555555555555555555", RootOwnerID: "55555555555555555555555555555555",
		ScopeID: "dddddddddddddddddddddddddddddddd", ProcessName: "EXCEL.EXE"}
	base := &launchedBehind{scopedFixture: fixture, launcherScope: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", excel: excel}
	modal := excel
	modal.Title = "First-run dialog"
	modal.WindowID = "66666666666666666666666666666666"
	modal.RootOwnerID = excel.WindowID
	f := &sameScopeModalAfterActivation{launchedBehind: base, modal: modal}
	v := &visionRuntime{backend: f, scopes: deviceGrant{}}
	_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "open", "app": "Excel", "expect_title": "Excel"}))
	if state["status"] != "verify_failed" || state["effect_dispatched"] != true || state["input_dispatched"] != false ||
		receipts[0]["phase"] != phaseVerifyFail || receipts[0]["code"] != "VERIFY_FAILED" {
		t.Fatalf("same-scope modal was reported ready: state=%#v receipt=%#v", state, receipts[0])
	}
}
