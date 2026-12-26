//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/desktopruntime"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// Live Spec011 qualification on a real X11 desktop session that is reserved
// for QA: capture through the worker process and XTEST input, repeated for
// every display geometry the output supports. The fixture is one window that
// belongs to the test. Display settings, pointer and focus are restored.
//
//	DOTWAY_UDR_NATIVE_X11=1 DISPLAY=:0 XAUTHORITY=... \
//	  <binary> -test.v -test.run '^TestUDRNativeX11Live$'
func init() {
	if len(os.Args) > 1 && os.Args[1] == desktopruntime.HiddenCaptureWorkerCommand && strings.HasSuffix(os.Args[0], ".test") {
		if err := captureWorkerCommand(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

const liveShade = 0x2564af

type liveX11 struct {
	t      *testing.T
	conn   *xgb.Conn
	root   xproto.Window
	window xproto.Window
	at     image.Rectangle
}

func (x *liveX11) place(at image.Point) {
	x.t.Helper()
	size := image.Pt(300, 200)
	x.at = image.Rectangle{Min: at, Max: at.Add(size)}
	if err := xproto.ConfigureWindowChecked(x.conn, x.window,
		xproto.ConfigWindowX|xproto.ConfigWindowY|xproto.ConfigWindowStackMode,
		[]uint32{uint32(at.X), uint32(at.Y), xproto.StackModeAbove}).Check(); err != nil {
		x.t.Fatal(err)
	}
	xproto.ClearArea(x.conn, true, x.window, 0, 0, 0, 0)
	if err := xproto.SetInputFocusChecked(x.conn, xproto.InputFocusParent, x.window, xproto.TimeCurrentTime).Check(); err != nil {
		x.t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond) // compositor
	x.events()
}

func (x *liveX11) events() []string {
	time.Sleep(60 * time.Millisecond)
	_, _ = xproto.GetInputFocus(x.conn).Reply() // round trip
	var out []string
	for {
		event, err := x.conn.PollForEvent()
		if event == nil && err == nil {
			return out
		}
		switch e := event.(type) {
		case xproto.ButtonPressEvent:
			out = append(out, fmt.Sprintf("press %d %d,%d", e.Detail, e.RootX, e.RootY))
		case xproto.ButtonReleaseEvent:
			out = append(out, fmt.Sprintf("release %d %d,%d", e.Detail, e.RootX, e.RootY))
		case xproto.KeyPressEvent:
			out = append(out, fmt.Sprintf("key+ %d", e.Detail))
		case xproto.KeyReleaseEvent:
			out = append(out, fmt.Sprintf("key- %d", e.Detail))
		}
	}
}

func (x *liveX11) pointer() (image.Point, uint16) {
	x.t.Helper()
	reply, err := xproto.QueryPointer(x.conn, x.root).Reply()
	if err != nil {
		x.t.Fatal(err)
	}
	return image.Pt(int(reply.RootX), int(reply.RootY)), reply.Mask
}

func xrandr(t *testing.T, args ...string) error {
	t.Helper()
	out, err := exec.Command("xrandr", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("xrandr %v: %w: %s", args, err, out)
	}
	time.Sleep(1500 * time.Millisecond)
	return nil
}

func liveEvidence(t *testing.T, name string, fields map[string]any) {
	t.Helper()
	fields["case"] = name
	line, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("DOTWAY_NATIVE_EVIDENCE " + string(line))
}

func TestUDRNativeX11Live(t *testing.T) {
	if os.Getenv("DOTWAY_UDR_NATIVE_X11") != "1" {
		t.Skip("set DOTWAY_UDR_NATIVE_X11=1 on a desktop session reserved for QA")
	}
	ctx := t.Context()
	conn, err := xgb.NewConn()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	setup := xproto.Setup(conn)
	x := &liveX11{t: t, conn: conn, root: setup.DefaultScreen(conn).Root}
	before, _ := x.pointer()
	focus, err := xproto.GetInputFocus(conn).Reply()
	if err != nil {
		t.Fatal(err)
	}
	output := ""
	listing, err := exec.Command("xrandr").Output()
	if err != nil {
		t.Fatal(err)
	}
	mode := ""
	for line := range strings.SplitSeq(string(listing), "\n") {
		if strings.Contains(line, " connected") && output == "" {
			output = strings.Fields(line)[0]
		}
		if strings.Contains(line, "*") && mode == "" {
			mode = strings.Fields(line)[0]
		}
	}
	if output == "" || mode == "" {
		t.Fatalf("no active output: %s", listing)
	}
	changed := false // an isolated server such as Xvfb has a fixed output
	restore := func() {
		_ = exec.Command("xrandr", "--delmonitor", "UDR-L").Run()
		_ = exec.Command("xrandr", "--delmonitor", "UDR-R").Run()
		if !changed {
			return
		}
		if err := xrandr(t, "--output", output, "--mode", mode, "--rotate", "normal", "--scale", "1x1", "--pos", "0x0"); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() {
		restore()
		xproto.SetInputFocus(conn, focus.RevertTo, focus.Focus, xproto.TimeCurrentTime)
		xproto.WarpPointer(conn, 0, x.root, 0, 0, 0, 0, int16(before.X), int16(before.Y))
		_, _ = xproto.GetInputFocus(conn).Reply()
	})

	x.window, err = xproto.NewWindowId(conn)
	if err != nil {
		t.Fatal(err)
	}
	if err := xproto.CreateWindowChecked(conn, 0, x.window, x.root, 100, 100, 300, 200, 0, xproto.WindowClassInputOutput, 0,
		xproto.CwBackPixel|xproto.CwOverrideRedirect|xproto.CwEventMask,
		[]uint32{liveShade, 1, xproto.EventMaskKeyPress | xproto.EventMaskKeyRelease | xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease}).Check(); err != nil {
		t.Fatal(err)
	}
	defer xproto.DestroyWindow(conn, x.window)
	if err := xproto.MapWindowChecked(conn, x.window).Check(); err != nil {
		t.Fatal(err)
	}

	worker, err := desktopruntime.StartCaptureWorkerProcess(ctx, buildinfo.Agent(), 1)
	if err != nil {
		t.Fatal(err)
	}
	var stop error
	var stopAt int
	focused := func() bool {
		reply, err := xproto.GetInputFocus(conn).Reply()
		return err == nil && reply.Focus == x.window
	}
	rt, err := desktopruntime.Open(ctx, desktopruntime.Config{
		Mode: "auto", DefaultTimeout: 3 * time.Second, MaxPixels: computer.MaxCapturePixels,
		CaptureClient: worker.Client(), InputBackend: computer.NewX11UDRInputBackend(),
		InputFence: func(_ context.Context, check desktopruntime.FenceCheck) error {
			if stop != nil && check.SequenceIndex >= stopAt {
				return stop
			}
			if !focused() {
				return &desktopruntime.Error{Category: "SCOPE_DENIED", Message: "fixture lost the focus"}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	solid := func(frame desktopruntime.CaptureResult, area image.Rectangle) error {
		img := &image.RGBA{Pix: frame.Bytes, Stride: frame.Stride, Rect: image.Rect(0, 0, frame.OutputWidth, frame.OutputHeight)}
		if img.Bounds().Size() != area.Size() {
			return fmt.Errorf("frame is %v, want %v", img.Bounds().Size(), area.Size())
		}
		inner := x.at.Inset(4).Sub(area.Min)
		for y := inner.Min.Y; y < inner.Max.Y; y += 5 {
			for px := inner.Min.X; px < inner.Max.X; px += 5 {
				if c := img.RGBAAt(px, y); c.R != 0x25 || c.G != 0x64 || c.B != 0xaf || c.A != 0xff {
					return fmt.Errorf("pixel (%d,%d) is %v", px, y, c)
				}
			}
		}
		return nil
	}
	rectangle := func(r desktopruntime.Rect) image.Rectangle { return image.Rect(r.X, r.Y, r.X+r.Width, r.Y+r.Height) }

	var previous desktopruntime.Target
	for _, cohort := range []struct {
		name string
		args [][]string
		want int
	}{
		{"native", nil, 1},
		{"rotated left", [][]string{{"--output", output, "--rotate", "left"}}, 1},
		{"rotated inverted", [][]string{{"--output", output, "--rotate", "inverted"}}, 1},
		{"rotated right", [][]string{{"--output", output, "--rotate", "right"}}, 1},
		{"scaled 1.25", [][]string{{"--output", output, "--rotate", "normal", "--scale", "1.25x1.25"}}, 1},
		{"mode 1024x768", [][]string{{"--output", output, "--scale", "1x1", "--mode", "1024x768"}}, 1},
		{"two monitors", [][]string{
			{"--output", output, "--mode", mode},
			{"--setmonitor", "UDR-L", "640/160x800/200+0+0", output},
			{"--setmonitor", "UDR-R", "640/160x800/200+640+0", "none"},
		}, 2},
		{"monitor removed", [][]string{{"--delmonitor", "UDR-R"}, {"--delmonitor", "UDR-L"}}, 1},
	} {
		t.Run(cohort.name, func(t *testing.T) {
			for _, args := range cohort.args {
				if err := xrandr(t, args...); err != nil {
					t.Skipf("NOT RUN: %v", err)
				}
				changed = changed || args[0] == "--output" && !slices.Equal(args, []string{"--output", output, "--mode", mode})
			}
			targets, err := rt.Targets(ctx, desktopruntime.TargetQuery{Kinds: []string{"display"}})
			if err != nil || len(targets) != cohort.want {
				t.Fatalf("targets=%+v err=%v", targets, err)
			}
			if previous.ID != "" {
				if _, err := rt.Capture(ctx, desktopruntime.CaptureRequest{TargetID: previous.ID}); err == nil {
					t.Fatal("a target from the previous topology still captures")
				}
			}
			slices.SortFunc(targets, func(a, b desktopruntime.Target) int { return a.Bounds.X - b.Bounds.X })
			target := targets[len(targets)-1]
			previous = target
			display := rectangle(target.Bounds)
			x.place(display.Min.Add(display.Size().Div(2)).Sub(image.Pt(150, 100)))
			frame, err := rt.Capture(ctx, desktopruntime.CaptureRequest{TargetID: target.ID})
			if err != nil {
				t.Fatal(err)
			}
			if err := solid(frame, display); err != nil {
				t.Fatalf("display capture: %v", err)
			}
			region := desktopruntime.Rect{X: x.at.Min.X, Y: x.at.Min.Y, Width: x.at.Dx(), Height: x.at.Dy()}
			part, err := rt.Capture(ctx, desktopruntime.CaptureRequest{TargetID: target.ID, Region: &region})
			if err != nil {
				t.Fatal(err)
			}
			if err := solid(part, x.at); err != nil {
				t.Fatalf("region capture: %v", err)
			}
			// Click through a frame that was scaled down, like a real client.
			small, err := rt.Capture(ctx, desktopruntime.CaptureRequest{TargetID: target.ID, Output: desktopruntime.Output{MaxWidth: display.Dx() * 2 / 3}})
			if err != nil {
				t.Fatal(err)
			}
			ac := desktopruntime.InputActionContext{TargetID: target.ID, FrameID: small.FrameID, SessionGeneration: target.SessionGeneration, TopologyGeneration: target.TopologyGeneration}
			exact := 0
			for i := 0; i < 5; i++ {
				goal := x.at.Min.Add(image.Pt(20+i*60, 15+i*40)).Sub(display.Min)
				p := desktopruntime.InputPoint{X: goal.X * small.OutputWidth / display.Dx(), Y: goal.Y * small.OutputHeight / display.Dy()}
				px, py, ok := desktopruntime.MapImagePoint(small.Source, small.OutputWidth, small.OutputHeight, p.X, p.Y)
				if !ok {
					t.Fatal("point is outside the frame")
				}
				receipt, err := rt.Click(ctx, desktopruntime.ClickInputRequest{Context: ac, Point: p, Button: "left", Count: 1})
				if err != nil || receipt.Phase != "sequence_completed" {
					t.Fatalf("click receipt=%+v err=%v", receipt, err)
				}
				at, _ := x.pointer()
				want := []string{fmt.Sprintf("press 1 %d,%d", px, py), fmt.Sprintf("release 1 %d,%d", px, py)}
				if got := x.events(); at != image.Pt(px, py) || !slices.Equal(got, want) {
					t.Fatalf("pointer=%v events=%v want=%v", at, got, want)
				}
				exact++
			}
			liveEvidence(t, "x11_geometry", map[string]any{
				"cohort": cohort.name, "displays": len(targets), "display": target.Bounds, "topology_generation": target.TopologyGeneration,
				"backend": frame.Backend, "display_correct": true, "region_correct": true, "exact_clicks": exact,
			})
		})
	}

	t.Run("input primitives", func(t *testing.T) {
		restore()
		targets, err := rt.Targets(ctx, desktopruntime.TargetQuery{Kinds: []string{"display"}})
		if err != nil || len(targets) != 1 {
			t.Fatalf("targets=%+v err=%v", targets, err)
		}
		target := targets[0]
		x.place(image.Pt(400, 300))
		region := desktopruntime.Rect{X: x.at.Min.X, Y: x.at.Min.Y, Width: x.at.Dx(), Height: x.at.Dy()}
		frame, err := rt.Capture(ctx, desktopruntime.CaptureRequest{TargetID: target.ID, Region: &region})
		if err != nil {
			t.Fatal(err)
		}
		ac := desktopruntime.InputActionContext{TargetID: target.ID, FrameID: frame.FrameID, SessionGeneration: target.SessionGeneration, TopologyGeneration: target.TopologyGeneration}
		from, to := desktopruntime.InputPoint{X: 30, Y: 30}, desktopruntime.InputPoint{X: 200, Y: 150}
		done := func(name string, receipt desktopruntime.InputReceipt, err error) []string {
			t.Helper()
			if _, mask := x.pointer(); err != nil || receipt.Phase != "sequence_completed" || mask != 0 {
				t.Fatalf("%s receipt=%+v err=%v mask=%#x", name, receipt, err, mask)
			}
			return x.events()
		}
		receipt, err := rt.Scroll(ctx, desktopruntime.ScrollInputRequest{Context: ac, Point: from, DX: 1, DY: -2})
		if got := done("scroll", receipt, err); len(got) != 6 || !strings.HasPrefix(got[0], "press 5") || !strings.HasPrefix(got[4], "press 7") {
			t.Fatalf("scroll=%v", got)
		}
		receipt, err = rt.Drag(ctx, desktopruntime.DragInputRequest{Context: ac, From: from, To: to, Button: "left", Steps: 8, Duration: 80 * time.Millisecond})
		if got := done("drag", receipt, err); !slices.Equal(got, []string{"press 1 430,330", "release 1 600,450"}) {
			t.Fatalf("drag=%v", got)
		}
		receipt, err = rt.Key(ctx, desktopruntime.KeyInputRequest{Context: ac, Chord: desktopruntime.KeyChord{Key: "a", Modifiers: []string{"ctrl", "shift"}}})
		if got := done("chord", receipt, err); len(got) != 6 || !strings.HasPrefix(got[2], "key+") || !strings.HasPrefix(got[3], "key-") {
			t.Fatalf("chord=%v", got)
		}
		receipt, err = rt.Key(ctx, desktopruntime.KeyInputRequest{Context: ac, Chord: desktopruntime.KeyChord{Key: "-", Modifiers: []string{"ctrl"}}})
		if got := done("punctuation chord", receipt, err); len(got) != 4 {
			t.Fatalf("punctuation chord=%v", got)
		}
		const text = "Dotway 42!"
		receipt, err = rt.TypeText(ctx, desktopruntime.TypeTextInputRequest{Context: ac, Text: text})
		pressed := 0
		for _, e := range done("text", receipt, err) {
			if strings.HasPrefix(e, "key+") {
				pressed++
			}
		}
		if pressed < len(text) {
			t.Fatalf("text produced %d key presses", pressed)
		}
		stop, stopAt = &desktopruntime.Error{Category: "STOPPED", Message: "fixture stop"}, 4
		receipt, err = rt.Drag(ctx, desktopruntime.DragInputRequest{Context: ac, From: from, To: to, Button: "left", Steps: 8})
		stop = nil
		_, mask := x.pointer()
		if got := x.events(); err == nil || receipt.Phase != "outcome_unknown" || receipt.Cleanup != "complete" || mask != 0 || len(got) != 2 {
			t.Fatalf("stopped drag receipt=%+v err=%v mask=%#x events=%v", receipt, err, mask, got)
		}
		// Focus moved away: nothing may be sent.
		xproto.SetInputFocus(conn, xproto.InputFocusPointerRoot, xproto.InputFocusPointerRoot, xproto.TimeCurrentTime)
		_, _ = xproto.GetInputFocus(conn).Reply()
		receipt, err = rt.TypeText(ctx, desktopruntime.TypeTextInputRequest{Context: ac, Text: "x"})
		var typed *desktopruntime.Error
		if got := x.events(); !errors.As(err, &typed) || typed.Category != "SCOPE_DENIED" || receipt.Phase != "blocked_before_send" || len(got) != 0 {
			t.Fatalf("lost focus receipt=%+v err=%v events=%v", receipt, err, got)
		}
		x.place(image.Pt(400, 300))
		var moves []time.Duration
		for i := 0; i < 50; i++ {
			started := time.Now()
			receipt, err := rt.Move(ctx, desktopruntime.MoveInputRequest{Context: ac, Point: desktopruntime.InputPoint{X: 10 + i*5, Y: 10 + i*3}})
			moves = append(moves, time.Since(started))
			if at, _ := x.pointer(); err != nil || receipt.Phase != "sequence_completed" || at != image.Pt(410+i*5, 310+i*3) {
				t.Fatalf("move %d receipt=%+v err=%v pointer=%v", i, receipt, err, at)
			}
		}
		slices.Sort(moves)
		liveEvidence(t, "x11_input", map[string]any{
			"scroll": true, "drag": true, "chord": true, "punctuation_chord": true, "text": true, "stopped_drag_released": true,
			"lost_focus_events": 0, "moves": len(moves), "move_p50_us": moves[25].Microseconds(), "move_p95_us": moves[47].Microseconds(),
		})
	})
}
