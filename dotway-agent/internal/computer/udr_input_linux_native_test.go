//go:build linux && !android

package computer

import (
	"errors"
	"image"
	"testing"
	"time"

	"dotway.dev/agent/internal/desktopruntime"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

func TestX11UDRInputRuntimeEndToEnd(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	if err := xtest.Init(x.conn); err != nil {
		t.Fatal(err)
	}
	fixtureWindow(t, x)

	rt, err := desktopruntime.Open(ctx, desktopruntime.Config{
		Mode: "synthetic", DefaultTimeout: time.Second,
		InputBackend: NewX11UDRInputBackend(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	targets, err := rt.Targets(ctx, desktopruntime.TargetQuery{Kinds: []string{"display"}, PrimaryOnly: true})
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets=%#v err=%v", targets, err)
	}
	target := targets[0]
	frame, err := rt.Capture(ctx, desktopruntime.CaptureRequest{TargetID: target.ID})
	if err != nil {
		t.Fatal(err)
	}
	ac := desktopruntime.InputActionContext{
		TargetID: target.ID, FrameID: frame.FrameID,
		SessionGeneration: target.SessionGeneration, TopologyGeneration: target.TopologyGeneration,
	}

	if rec, err := rt.Move(ctx, desktopruntime.MoveInputRequest{
		Context: ac, Point: desktopruntime.InputPoint{X: 40, Y: 50},
	}); err != nil || rec.Phase != "sequence_completed" {
		t.Fatalf("move receipt=%#v err=%v", rec, err)
	}
	if rec, err := rt.Click(ctx, desktopruntime.ClickInputRequest{
		Context: ac, Point: desktopruntime.InputPoint{X: 42, Y: 52}, Button: "left", Count: 1,
	}); err != nil || rec.Phase != "sequence_completed" {
		t.Fatalf("click receipt=%#v err=%v", rec, err)
	}
	if rec, err := rt.Scroll(ctx, desktopruntime.ScrollInputRequest{
		Context: ac, Point: desktopruntime.InputPoint{X: 42, Y: 52}, DX: 1, DY: -1,
	}); err != nil || rec.Phase != "sequence_completed" {
		t.Fatalf("scroll receipt=%#v err=%v", rec, err)
	}
	if rec, err := rt.Drag(ctx, desktopruntime.DragInputRequest{
		Context: ac,
		From:    desktopruntime.InputPoint{X: 42, Y: 52},
		To:      desktopruntime.InputPoint{X: 80, Y: 90},
		Button:  "left", Duration: 12 * time.Millisecond, Steps: 3,
	}); err != nil || rec.Phase != "sequence_completed" {
		t.Fatalf("drag receipt=%#v err=%v", rec, err)
	}
	if rec, err := rt.Key(ctx, desktopruntime.KeyInputRequest{
		Context: ac, Chord: desktopruntime.KeyChord{Key: "a", Modifiers: []string{"ctrl"}}, Repeat: 1,
	}); err != nil || rec.Phase != "sequence_completed" {
		t.Fatalf("key receipt=%#v err=%v", rec, err)
	}
	if rec, err := rt.TypeText(ctx, desktopruntime.TypeTextInputRequest{
		Context: ac, Text: "A1",
	}); err != nil || rec.Phase != "sequence_completed" {
		t.Fatalf("text receipt=%#v err=%v", rec, err)
	}

	state, err := xproto.QueryPointer(x.conn, x.root).Reply()
	if err != nil || image.Pt(int(state.RootX), int(state.RootY)) != image.Pt(80, 90) {
		t.Fatalf("final pointer=%+v err=%v", state, err)
	}

	// Hold Ctrl as pre-existing physical/user state in the isolated fixture.
	codes, err := x.keycodes(0xffe3)
	if err != nil {
		t.Fatal(err)
	}
	ctrl := codes[0xffe3]
	if err := x.input(xproto.KeyPress, ctrl, image.Point{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = x.input(xproto.KeyRelease, ctrl, image.Point{}) })
	state, err = xproto.QueryPointer(x.conn, x.root).Reply()
	if err != nil || state.Mask&xproto.KeyButMaskControl == 0 {
		t.Fatalf("fixture Ctrl was not held: %+v err=%v", state, err)
	}
	rec, err := rt.Click(ctx, desktopruntime.ClickInputRequest{
		Context: ac, Point: desktopruntime.InputPoint{X: 82, Y: 92}, Button: "left", Count: 1,
	})
	var de *desktopruntime.Error
	if err == nil || !errors.As(err, &de) || de.Category != "INPUT_CONFLICT" ||
		rec.Phase != "blocked_before_send" {
		t.Fatalf("physical conflict receipt=%#v err=%v", rec, err)
	}
	state, err = xproto.QueryPointer(x.conn, x.root).Reply()
	if err != nil || state.Mask&xproto.KeyButMaskControl == 0 {
		t.Fatalf("runtime released pre-existing Ctrl: %+v err=%v", state, err)
	}
	if err := x.input(xproto.KeyRelease, ctrl, image.Point{}); err != nil {
		t.Fatal(err)
	}

	rec, err = rt.TypeText(ctx, desktopruntime.TypeTextInputRequest{Context: ac, Text: "😀"})
	if err == nil || !errors.As(err, &de) || rec.Phase != "blocked_before_send" {
		t.Fatalf("unsupported text receipt=%#v err=%v", rec, err)
	}
}

func TestX11UDRInputRuntimePerformance(t *testing.T) {
	if testing.Short() {
		t.Skip("performance fixture skipped in short mode")
	}
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	if err := xtest.Init(x.conn); err != nil {
		t.Fatal(err)
	}
	fixtureWindow(t, x)

	rt, err := desktopruntime.Open(ctx, desktopruntime.Config{
		Mode: "synthetic", DefaultTimeout: time.Second,
		InputBackend: NewX11UDRInputBackend(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	targets, err := rt.Targets(ctx, desktopruntime.TargetQuery{Kinds: []string{"display"}, PrimaryOnly: true})
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets=%#v err=%v", targets, err)
	}
	target := targets[0]
	frame, err := rt.Capture(ctx, desktopruntime.CaptureRequest{TargetID: target.ID})
	if err != nil {
		t.Fatal(err)
	}
	ac := desktopruntime.InputActionContext{
		TargetID: target.ID, FrameID: frame.FrameID,
		SessionGeneration: target.SessionGeneration, TopologyGeneration: target.TopologyGeneration,
	}

	const samples = 50
	latencies := make([]time.Duration, 0, samples)
	for i := 0; i < samples; i++ {
		start := time.Now()
		rec, err := rt.Move(ctx, desktopruntime.MoveInputRequest{
			Context: ac,
			Point:   desktopruntime.InputPoint{X: 30 + i%50, Y: 40 + i%50},
		})
		if err != nil || rec.Phase != "sequence_completed" {
			t.Fatalf("sample %d receipt=%#v err=%v", i, rec, err)
		}
		latencies = append(latencies, time.Since(start))
	}
	sorted := append([]time.Duration(nil), latencies...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	t.Logf("X11 UDR Move samples=%d p50_us=%d p95_us=%d p99_us=%d",
		samples,
		sorted[samples/2].Microseconds(),
		sorted[(samples*95/100)-1].Microseconds(),
		sorted[(samples*99/100)-1].Microseconds(),
	)
}
