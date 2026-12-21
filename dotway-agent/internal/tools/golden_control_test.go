package tools

import (
	"context"
	"errors"
	"image"
	"os"
	"os/exec"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

type goldenBackend struct{ checkErr error }

func (g goldenBackend) CheckCaptureSession(context.Context) error { return g.checkErr }
func (goldenBackend) Capture(context.Context, *image.Rectangle) (image.Image, error) {
	return image.NewRGBA(image.Rect(0, 0, 1, 1)), nil
}
func (goldenBackend) ActiveWindow(context.Context) (computer.Window, error) {
	return computer.Window{Bounds: computer.Bounds{Width: 1, Height: 1}}, nil
}
func (goldenBackend) Displays(context.Context) ([]computer.Display, error)   { return nil, nil }
func (goldenBackend) Click(context.Context, image.Point, string, bool) error { return nil }
func (goldenBackend) Type(context.Context, string, time.Duration) error      { return nil }
func (goldenBackend) ReadClipboard(context.Context) (string, error)          { return "", nil }
func (goldenBackend) WriteClipboard(context.Context, string) error           { return nil }

type goldenLease struct {
	stop   chan struct{}
	closed atomic.Bool
}

func (l *goldenLease) Stopped() <-chan struct{} { return l.stop }
func (l *goldenLease) Close() error {
	l.closed.Store(true)
	return nil
}

type goldenIndicator struct {
	mode     computer.ControlMode
	begun    atomic.Bool
	beginErr error
	lease    *goldenLease
}

func (g *goldenIndicator) BeginControl(_ context.Context, request computer.ControlIndicatorRequest) (computer.ControlLease, error) {
	if g.beginErr != nil {
		return nil, g.beginErr
	}
	g.mode = request.Mode
	g.begun.Store(true)
	g.lease = &goldenLease{stop: make(chan struct{})}
	return g.lease, nil
}

func TestDesktopControlModeClassifiesSensitiveCalls(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   map[string]any
		mode   computer.ControlMode
		active bool
	}{
		{name: "screen.capture", mode: computer.ControlObserving, active: true},
		{name: "screen.watch_changes", mode: computer.ControlObserving, active: true},
		{name: "desktop.read_value", mode: computer.ControlObserving, active: true},
		{name: "desktop.click", mode: computer.ControlControlling, active: true},
		{name: "desktop.write_clipboard", mode: computer.ControlControlling, active: true},
		{name: "screen.get_displays", active: false},
		{name: "desktop.capabilities", active: false},
		{name: "desktop.use", args: map[string]any{"actions": []any{map[string]any{"type": "observe"}}}, mode: computer.ControlObserving, active: true},
		{name: "desktop.use", args: map[string]any{"actions": []any{map[string]any{"type": "wait_for"}, map[string]any{"type": "type"}}}, mode: computer.ControlControlling, active: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode, active := desktopControlMode(tc.name, tc.args)
			if mode != tc.mode || active != tc.active {
				t.Fatalf("mode/active=%q/%v want %q/%v", mode, active, tc.mode, tc.active)
			}
		})
	}
}

func TestGoldenControlVisibleBeforeHandlerAndClosedAfter(t *testing.T) {
	indicator := &goldenIndicator{}
	v := &visionRuntime{backend: goldenBackend{}, indicator: indicator}
	result, err := v.withControlIndicator(t.Context(), "screen.capture", nil, func(context.Context, map[string]any) (any, error) {
		if !indicator.begun.Load() || indicator.lease == nil {
			t.Fatal("handler ran before Golden Control became visible")
		}
		return "captured", nil
	})
	if err != nil || result != "captured" || indicator.mode != computer.ControlObserving || !indicator.lease.closed.Load() {
		t.Fatalf("result=%v err=%v mode=%q closed=%v", result, err, indicator.mode, indicator.lease.closed.Load())
	}
}

func TestGoldenControlLocalStopCancelsAndProjectsReceipt(t *testing.T) {
	indicator := &goldenIndicator{}
	var stopped atomic.Int32
	v := &visionRuntime{backend: goldenBackend{}, indicator: indicator, localStop: func() { stopped.Add(1) }}
	result, err := v.withControlIndicator(t.Context(), "desktop.click", nil, func(ctx context.Context, _ map[string]any) (any, error) {
		close(indicator.lease.stop)
		<-ctx.Done()
		return map[string]any{
			"structuredContent": map[string]any{"effect_dispatched": false},
			"content":           []any{},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	state := result.(map[string]any)["structuredContent"].(map[string]any)
	if state["code"] != "LOCAL_STOP" || state["status"] != "stopped" || state["retryable"] != false || stopped.Load() != 1 || !indicator.lease.closed.Load() {
		t.Fatalf("state=%#v stopped=%d closed=%v", state, stopped.Load(), indicator.lease.closed.Load())
	}
}

func TestGoldenControlLocalStopClearsWatcherPixelsImmediately(t *testing.T) {
	indicator := &goldenIndicator{}
	watchCtx, watchCancel := context.WithCancel(context.Background())
	owner := desktopActor{device: "fixture-device", actor: "fixture-owner"}
	frame := &desktopFrame{data: "fixture-pixels", capturedAt: time.Now()}
	v := &visionRuntime{
		backend: goldenBackend{}, indicator: indicator, localStop: func() {},
		watches: map[desktopActor]*desktopWatch{
			owner: {cancel: watchCancel, frame: frame},
		},
		frameOwner: owner, frame: frame,
	}
	_, err := v.withControlIndicator(t.Context(), "screen.watch_changes", nil, func(ctx context.Context, _ map[string]any) (any, error) {
		close(indicator.lease.stop)
		<-ctx.Done()
		return map[string]any{
			"structuredContent": map[string]any{"effect_dispatched": false},
			"content":           []any{},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-watchCtx.Done():
	default:
		t.Fatal("Local Stop did not cancel the watcher context")
	}
	v.watchMu.Lock()
	defer v.watchMu.Unlock()
	if len(v.watches) != 0 || v.frame != nil || v.frameOwner != (desktopActor{}) {
		t.Fatalf("Local Stop retained watcher pixels/state: watches=%d frame=%v owner=%+v", len(v.watches), v.frame != nil, v.frameOwner)
	}
}

func TestGoldenControlPreflightAndVisibilityFailureFailClosed(t *testing.T) {
	indicator := &goldenIndicator{}
	v := &visionRuntime{backend: goldenBackend{checkErr: computer.ErrUnavailable}, indicator: indicator}
	called := false
	_, err := v.withControlIndicator(t.Context(), "screen.capture", nil, func(context.Context, map[string]any) (any, error) {
		called = true
		return nil, nil
	})
	if !errors.Is(err, computer.ErrUnavailable) || called || indicator.begun.Load() {
		t.Fatalf("preflight err=%v called=%v begun=%v", err, called, indicator.begun.Load())
	}

	indicator = &goldenIndicator{beginErr: errors.New("native overlay failed")}
	v = &visionRuntime{backend: goldenBackend{}, indicator: indicator}
	_, err = v.withControlIndicator(t.Context(), "desktop.type", nil, func(context.Context, map[string]any) (any, error) {
		called = true
		return nil, nil
	})
	if !errors.Is(err, computer.ErrUnavailable) || called {
		t.Fatalf("visibility err=%v called=%v", err, called)
	}
}

// Exercise the registered Computer Use entry point with an isolated policy
// and synthetic backend. No input or screenshots reach the real desktop.
func TestGoldenDesktopUseModes(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("isolated Linux policy")
	}
	const child = "DOTWAY_TEST_GOLDEN_MODES_CHILD"
	if os.Getenv(child) != "1" {
		c := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestGoldenDesktopUseModes$")
		c.Env = append(os.Environ(), child+"=1", "XDG_CONFIG_HOME="+t.TempDir())
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "tester", DeviceID: "fixture", ComputerUse: true})
	for _, tc := range []struct {
		action map[string]any
		mode   computer.ControlMode
	}{
		{map[string]any{"type": "observe", "mode": "window", "max_edge": 300}, computer.ControlObserving},
		{map[string]any{"type": "click", "x": 12, "y": 20}, computer.ControlControlling},
		{map[string]any{"type": "type", "text": "QA"}, computer.ControlControlling},
	} {
		f := newV2Fixture()
		indicator := &goldenIndicator{}
		registry, err := engine.NewRegistry()
		if err != nil {
			t.Fatal(err)
		}
		if err := registerVisionRuntime(registry, &visionRuntime{backend: f, indicator: indicator}); err != nil {
			t.Fatal(err)
		}
		result, err := registry.Call(ctx, "desktop.use", v2Args(tc.action))
		if err != nil || result.(map[string]any)["isError"] == true || indicator.mode != tc.mode || indicator.lease == nil || !indicator.lease.closed.Load() {
			t.Fatalf("%v: err=%v mode=%q want %q", tc.action["type"], err, indicator.mode, tc.mode)
		}
		if tc.mode == computer.ControlObserving && (f.captures == 0 || len(f.events) != 0) || tc.mode == computer.ControlControlling && len(f.events) == 0 {
			t.Fatalf("unexpected effects for %v", tc.action)
		}
	}
}

type invalidCaptureFixture struct{ *scopedFixture }

func (f invalidCaptureFixture) CaptureScoped(context.Context, image.Rectangle, func(computer.Window) bool) (image.Image, error) {
	return nil, computer.ErrCaptureInvalid
}

func TestGoldenInvalidCaptureStopsAndRecoversWithoutReplay(t *testing.T) {
	for _, closing := range []bool{false, true} {
		v, f, g := newScopedFixture()
		g.granted[f.window.ScopeID] = true
		v.backend = invalidCaptureFixture{f}
		observe := map[string]any{"type": "observe", "mode": "window"}
		input := map[string]any{"type": "type", "text": "QA"}
		args := v2Args(observe, input)
		if closing {
			args = v2Args(input)
			args["observe"] = map[string]any{"mode": "window"}
		}
		response, state, receipts := runV2(t, v, args)
		if state["code"] != "CAPTURE_INVALID" || state["status"] == "ready" || state["recovery"] == nil || state["observation"] != nil || response["isError"] != true {
			t.Fatalf("unreported capture failure: %+v", state)
		}
		if closing {
			if len(f.events) != 1 || state["retryable"] != false || state["input_dispatched"] != true {
				t.Fatalf("lost dispatch: %+v", state)
			}
		} else if len(f.events) != 0 || receipts[1]["phase"] != phaseSkipped {
			t.Fatal("input after failed frame")
		}
		// Explicit observation after restoring the backend must not repeat typing.
		n := len(f.events)
		v.backend = f
		_, state, _ = runV2(t, v, v2Args(observe))
		if state["status"] != "ready" || state["observation"] == nil || len(f.events) != n {
			t.Fatalf("observe-only recovery: %+v", state)
		}
	}
}
