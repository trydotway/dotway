package tools

import (
	"context"
	"fmt"
	"image"
	"testing"

	"dotway.dev/agent/internal/computer"
)

// closingDialogFixture replays Dev5 LibreOffice: Enter closes the "Tip of
// the Day" dialog, and for a few reads the foreground window is gone before
// the window manager focuses the Calc document of the same application.
type closingDialogFixture struct {
	*v2Fixture
	gone int
}

func (f *closingDialogFixture) ActiveWindow(ctx context.Context) (computer.Window, error) {
	if f.gone > 0 {
		f.gone--
		return computer.Window{}, fmt.Errorf("%w: BadDrawable", computer.ErrWindowChanging)
	}
	return f.v2Fixture.ActiveWindow(ctx)
}

func TestDesktopUseV2SettleWaitsOutClosingDialog(t *testing.T) {
	f := &closingDialogFixture{v2Fixture: newV2Fixture()}
	f.window.Title = "Tip of the Day: 1/225"
	document := computer.Window{Title: "Untitled 1 - LibreOffice Calc", Bounds: computer.Bounds{Width: 600, Height: 400},
		WindowID: "22222222222222222222222222222222", ScopeID: f.window.ScopeID, ProcessName: f.window.ProcessName}
	f.onKey = func() {
		if f.keys == 1 {
			f.gone = 3
			f.window = document
		}
	}
	v := &visionRuntime{backend: f}
	args := v2Args(map[string]any{"type": "key", "keys": "enter"}, map[string]any{"type": "key", "keys": "ctrl+home"})
	args["settle"] = fastSettle
	response, state, receipts := runV2(t, v, args)
	if response["isError"] == true || state["status"] != "ready" || state["completed"] != 2 || f.keys != 2 {
		t.Fatalf("closing dialog failed the batch: keys=%d state=%#v", f.keys, state)
	}
	if receipts[0]["phase"] != phaseSettled || receipts[0]["code"] != nil {
		t.Fatalf("first key should settle on the document window: %#v", receipts[0])
	}
}

// stackMovingCapture replays the Windows test host 2026-12-09: Enter closes Excel's Go To
// dialog; the settle capture sees the window stack change and must retry
// instead of failing the action that already worked.
type stackMovingCapture struct {
	*v2Fixture
	failures int
}

func (f *stackMovingCapture) Capture(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	if f.failures > 0 {
		f.failures--
		return nil, fmt.Errorf("%w: window stack changed during scoped capture; observe again", computer.ErrWindowChanging)
	}
	return f.v2Fixture.Capture(ctx, region)
}

func TestDesktopUseV2SettleRetriesStackChangeDuringCapture(t *testing.T) {
	f := &stackMovingCapture{v2Fixture: newV2Fixture()}
	f.onKey = func() {
		if f.keys == 1 {
			f.failures = 2
		}
	}
	v := &visionRuntime{backend: f}
	args := v2Args(map[string]any{"type": "key", "keys": "enter"}, map[string]any{"type": "key", "keys": "ctrl+t"})
	args["settle"] = fastSettle
	_, state, receipts := runV2(t, v, args)
	if state["status"] != "ready" || state["completed"] != 2 || f.keys != 2 || receipts[0]["phase"] != phaseSettled {
		t.Fatalf("stack change during settle capture failed the batch: keys=%d state=%#v", f.keys, state)
	}
}

func TestDesktopUseV2SettleTimesOutWhileWindowKeepsChanging(t *testing.T) {
	f := &closingDialogFixture{v2Fixture: newV2Fixture()}
	f.onKey = func() { f.gone = 1 << 20 }
	v := &visionRuntime{backend: f}
	args := v2Args(map[string]any{"type": "key", "keys": "enter"})
	args["settle"] = fastSettle
	_, state, receipts := runV2(t, v, args)
	if receipts[0]["phase"] == phaseUnknown || receipts[0]["code"] != "SETTLE_TIMEOUT" {
		t.Fatalf("a window that never reappears is a settle timeout, not a native failure: %#v %#v", receipts[0], state)
	}
}
