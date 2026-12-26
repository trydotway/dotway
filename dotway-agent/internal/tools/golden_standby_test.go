package tools

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

type testPresentation struct {
	goldenLease
	current    bool
	follow     func() bool
	follows    int
	presentErr error
	modes      []computer.ControlMode
	titles     []string
}

func (p *testPresentation) PresentationCurrent(context.Context) bool { return p.current }
func (p *testPresentation) Follow(context.Context) bool {
	p.follows++
	return p.follow == nil || p.follow()
}
func (p *testPresentation) Present(_ context.Context, m computer.ControlMode) error {
	if p.presentErr != nil {
		return p.presentErr
	}
	p.modes = append(p.modes, m)
	return nil
}
func (p *testPresentation) UpdateTask(_ context.Context, title string) error {
	p.titles = append(p.titles, title)
	return nil
}

type presentationFactory struct{ created []*testPresentation }

func (f *presentationFactory) BeginControl(_ context.Context, r computer.ControlIndicatorRequest) (computer.ControlLease, error) {
	d := &testPresentation{current: true, goldenLease: goldenLease{stop: make(chan struct{})}, modes: []computer.ControlMode{r.Mode}}
	if r.TaskTitle != "" {
		d.titles = append(d.titles, r.TaskTitle)
	}
	f.created = append(f.created, d)
	return d, nil
}
func standbyCall(t *testing.T, v *visionRuntime, session chan struct{}, actor, name string) context.Context {
	t.Helper()
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: actor, DeviceID: "qa", SessionID: actor + "-session", SessionDone: session, ComputerUse: true})
	var op context.Context
	_, err := v.withControlIndicator(ctx, name, nil, func(c context.Context, _ map[string]any) (any, error) {
		op = c
		if c.Err() != nil {
			t.Fatal("operation already ended")
		}
		return "done", nil
	})
	if err != nil || op == nil || op.Err() == nil {
		t.Fatalf("operation leaked or failed: %v", err)
	}
	synctest.Wait()
	return ctx
}

func TestGoldenStandbyReuseAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		factory := &presentationFactory{}
		v := &visionRuntime{backend: goldenBackend{}, indicator: factory, scopes: deviceGrant{}}
		session := make(chan struct{})
		for _, name := range []string{"screen.capture", "desktop.click", "screen.capture_region"} {
			standbyCall(t, v, session, "alice", name)
			time.Sleep(4 * time.Second)
		}
		if len(factory.created) != 1 {
			t.Fatal("recreated overlay between calls")
		}
		d := factory.created[0]
		want := []computer.ControlMode{computer.ControlObserving, computer.ControlStandby, computer.ControlControlling, computer.ControlStandby, computer.ControlObserving, computer.ControlStandby}
		if !slices.Equal(d.modes, want) {
			t.Fatal(d.modes)
		}
		time.Sleep(25999 * time.Millisecond)
		synctest.Wait()
		if d.closed.Load() {
			t.Fatal("expired before 30 seconds after last operation")
		}
		time.Sleep(2 * time.Millisecond)
		synctest.Wait()
		if !d.closed.Load() {
			t.Fatal("standby did not expire")
		}
	})
}

func TestGoldenStandbyFences(t *testing.T) {
	for _, reason := range []string{"stop", "revoke", "session", "scope", "generation", "actor", "error", "block"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &presentationFactory{}
				session := make(chan struct{})
				g := &fakeGrants{}
				stops := 0
				blocked := false
				v := &visionRuntime{backend: goldenBackend{}, indicator: f, scopes: g, localStop: func() { stops++ }, blocked: func() bool { return blocked }}
				ctx := standbyCall(t, v, session, "alice", "screen.capture")
				old := f.created[0]
				switch reason {
				case "stop":
					close(old.stop)
				case "session":
					close(session)
				case "scope":
					v.standby.mu.Lock()
					old.current = false
					v.standby.mu.Unlock()
				case "generation":
					v.standby.mu.Lock()
					g.generation++
					v.standby.mu.Unlock()
				case "block":
					v.standby.mu.Lock()
					blocked = true
					v.standby.mu.Unlock()
				case "revoke":
					v.revokePresentation()
				case "actor":
					standbyCall(t, v, session, "bob", "screen.capture")
				case "error":
					_, err := v.withControlIndicator(ctx, "screen.capture", nil, func(context.Context, map[string]any) (any, error) { return nil, errors.New("capture failed") })
					if err == nil {
						t.Fatal("handler failure lost")
					}
				}
				if reason == "scope" || reason == "generation" || reason == "block" {
					time.Sleep(151 * time.Millisecond)
				}
				synctest.Wait()
				if !old.closed.Load() || (reason == "stop") != (stops == 1) {
					t.Fatalf("%s closed=%t stops=%d", reason, old.closed.Load(), stops)
				}
				v.revokePresentation()
			})
		})
	}
}

// A click that opens a dialog keeps the frame. An observation that ends on
// another foreground does not, because the local user switched windows.
func TestGoldenStandbyFollowsOnlyControllingOperations(t *testing.T) {
	for _, tc := range []struct {
		name     string
		followed bool
		want     bool // frame still waiting after the call
	}{
		{"desktop.click", true, true},
		{"desktop.click", false, false}, // left a protected window or another monitor
		{"screen.capture", true, false},
	} {
		synctest.Test(t, func(t *testing.T) {
			f := &presentationFactory{}
			v := &visionRuntime{backend: goldenBackend{}, indicator: f, scopes: deviceGrant{}}
			ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "alice", DeviceID: "qa", SessionDone: make(chan struct{}), ComputerUse: true})
			_, err := v.withControlIndicator(ctx, tc.name, nil, func(context.Context, map[string]any) (any, error) {
				d := f.created[0]
				d.current = false // the foreground changed during the operation
				d.follow = func() bool {
					d.current = tc.followed
					return tc.followed
				}
				return "done", nil
			})
			synctest.Wait()
			d := f.created[0]
			if err != nil || d.closed.Load() == tc.want || (d.follows == 1) != (tc.name == "desktop.click") {
				t.Fatalf("%s followed=%t: closed=%t follows=%d err=%v", tc.name, tc.followed, d.closed.Load(), d.follows, err)
			}
			v.revokePresentation()
		})
	}
}

func TestGoldenStandbyReplacesFrameThatCannotRepaint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &presentationFactory{}
		v := &visionRuntime{backend: goldenBackend{}, indicator: f, scopes: deviceGrant{}}
		session := make(chan struct{})
		standbyCall(t, v, session, "alice", "screen.capture")
		f.created[0].presentErr = errors.New("label was not painted")
		standbyCall(t, v, session, "alice", "desktop.click")
		if len(f.created) != 2 || !f.created[0].closed.Load() || f.created[1].closed.Load() || f.created[1].modes[0] != computer.ControlControlling {
			t.Fatalf("stale frame was not replaced: %d frames", len(f.created))
		}
		v.revokePresentation()
	})
}

// Use the registered tool entry point with an isolated policy: waiting never
// captures or sends input, and a call without the owner's grant, a local
// block or a locked desktop removes the frame before anything else runs.
func TestGoldenStandbyRetiresThroughRegisteredTools(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("isolated Linux policy")
	}
	const child = "DOTWAY_TEST_GOLDEN_STANDBY_CHILD"
	if os.Getenv(child) != "1" {
		c := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestGoldenStandbyRetiresThroughRegisteredTools$")
		c.Env = append(os.Environ(), child+"=1", "XDG_CONFIG_HOME="+t.TempDir())
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	for _, reason := range []string{"idle", "revoked", "locked"} {
		synctest.Test(t, func(t *testing.T) {
			v, f, g := newScopedFixture()
			g.granted[f.window.ScopeID] = true
			frames := &presentationFactory{}
			v.indicator = frames
			registry, err := engine.NewRegistry()
			if err != nil {
				t.Fatal(err)
			}
			if err := registerVisionRuntime(registry, v); err != nil {
				t.Fatal(err)
			}
			meta := engine.ExecutionMeta{Actor: "alice", DeviceID: "qa", SessionDone: make(chan struct{}), ComputerUse: true}
			ctx := engine.WithExecutionMeta(t.Context(), meta)
			observe := v2Args(map[string]any{"type": "observe", "mode": "window", "max_edge": 300})
			if result, err := registry.Call(ctx, "desktop.use", observe); err != nil || result.(map[string]any)["isError"] == true {
				t.Fatalf("observe: %v %v", result, err)
			}
			frame, captures := frames.created[0], f.masked
			if frame.closed.Load() || captures == 0 {
				t.Fatal("no waiting frame after an observation")
			}
			switch reason {
			case "idle":
				time.Sleep(29 * time.Second)
				synctest.Wait()
				if frame.closed.Load() {
					t.Fatal("frame disappeared before 30 seconds")
				}
				time.Sleep(1100 * time.Millisecond)
			case "revoked":
				meta.ComputerUse = false
				if _, err := registry.Call(engine.WithExecutionMeta(t.Context(), meta), "desktop.use", observe); !errors.Is(err, computer.ErrComputerUseDisabled) {
					t.Fatalf("revoked call: %v", err)
				}
			case "locked":
				v.backend = lockedFixture{f}
				if _, err := registry.Call(ctx, "desktop.use", observe); !errors.Is(err, computer.ErrUnavailable) {
					t.Fatalf("locked call: %v", err)
				}
			}
			synctest.Wait()
			if !frame.closed.Load() || len(frames.created) != 1 || f.masked != captures || len(f.events) != 0 {
				t.Fatalf("%s: closed=%t frames=%d captures=%d->%d events=%v", reason, frame.closed.Load(), len(frames.created), captures, f.masked, f.events)
			}
		})
	}
}

type lockedFixture struct{ *scopedFixture }

func (lockedFixture) CheckCaptureSession(context.Context) error { return computer.ErrUnavailable }

func TestSpec009TaskContextUpdatesDuringWaitingAndExpiresWithPresentation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		factory := &presentationFactory{}
		taskContexts := NewTaskContextRegistry()
		v := &visionRuntime{backend: goldenBackend{}, indicator: factory, scopes: deviceGrant{}, taskContexts: taskContexts}
		session := make(chan struct{})
		meta := engine.ExecutionMeta{Actor: "alice", DeviceID: "qa", SessionID: "alice-session"}

		first := TaskContextUpdate{
			Actor: meta.Actor, DeviceID: meta.DeviceID, SessionID: meta.SessionID,
			Operation: "set", TaskID: "task-a", Revision: 1, DisplayTitle: "Updating Cloudflare DNS",
		}
		if ack, err := taskContexts.Apply(t.Context(), first); err != nil || ack.Rendered {
			t.Fatalf("pre-lease set=%+v err=%v", ack, err)
		}
		standbyCall(t, v, session, "alice", "screen.capture")
		if len(factory.created) != 1 {
			t.Fatalf("frames=%d", len(factory.created))
		}
		frame := factory.created[0]
		if len(frame.titles) == 0 || frame.titles[len(frame.titles)-1] != first.DisplayTitle {
			t.Fatalf("initial task title not rendered: %v", frame.titles)
		}
		if got := frame.modes[len(frame.modes)-1]; got != computer.ControlStandby {
			t.Fatalf("not waiting after successful call: %v", frame.modes)
		}

		second := first
		second.Operation = "update"
		second.Revision = 2
		second.DisplayTitle = "Reviewing AWS Bedrock access"
		ack, err := taskContexts.Apply(t.Context(), second)
		if err != nil || !ack.Rendered {
			t.Fatalf("waiting update=%+v err=%v", ack, err)
		}
		if got := frame.titles[len(frame.titles)-1]; got != second.DisplayTitle {
			t.Fatalf("waiting title=%q want %q", got, second.DisplayTitle)
		}

		time.Sleep(computer.IndicatorStandby + time.Millisecond)
		synctest.Wait()
		if !frame.closed.Load() {
			t.Fatal("standby presentation did not expire")
		}
		// The same conversation gets its title back after a pause, but not later.
		if got := taskContexts.Title(meta); got != second.DisplayTitle {
			t.Fatalf("title lost with the presentation: %q", got)
		}
		time.Sleep(taskContextPendingTTL)
		synctest.Wait()
		if got := taskContexts.Title(meta); got != "" {
			t.Fatalf("expired task title remained renderable: %q", got)
		}
	})
}
