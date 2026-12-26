package tools

import (
	"context"
	"errors"
	"image"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
)

// twoWindows has a letter of the person in front and a drawing behind it, on
// another display with a negative origin.
type twoWindows struct {
	*scopedFixture
	behind    computer.Window
	jumps     bool // the program comes to the front when it is clicked
	jumped    bool
	placed    computer.Display
	titleBar  bool
	windowRun int
}

func (f *twoWindows) ActiveWindow(ctx context.Context) (computer.Window, error) {
	if computer.WorkWindow(ctx) == f.behind.WindowID || f.jumped {
		return f.behind, nil
	}
	return f.window, nil
}

func (f *twoWindows) WindowAt(ctx context.Context, _ image.Point) (computer.Window, error) {
	return f.ActiveWindow(ctx)
}

func (f *twoWindows) FindWindow(_ context.Context, target computer.AppTarget, title string) (computer.Window, error) {
	for _, w := range []computer.Window{f.window, f.behind} {
		if (target.WindowID == "" || target.WindowID == w.WindowID) && title != "" && strings.Contains(w.Title, title) {
			return w, nil
		}
	}
	return computer.Window{}, computer.ErrAppNotFound
}

func (f *twoWindows) ClickWithOptions(ctx context.Context, p image.Point, _ string, _ int, _ computer.Modifier) error {
	if computer.WorkWindow(ctx) == "" {
		return errors.New("a click with the pointer of the person")
	}
	f.jumped = f.jumps
	f.events = append(f.events, "click "+p.String())
	return nil
}

func (f *twoWindows) Draw(ctx context.Context, points []image.Point) error {
	if computer.WorkWindow(ctx) == "" {
		return errors.New("a stroke with the pointer of the person")
	}
	f.events = append(f.events, "stroke")
	return nil
}

func (f *twoWindows) PlaceWindow(_ context.Context, w computer.Window, d computer.Display, at, size *image.Point) (computer.Window, error) {
	f.placed = d
	w.X, w.Y = d.X+10, d.Y+10
	if f.behind.WindowID == w.WindowID {
		f.behind = w
	} else {
		f.window = w
	}
	return w, nil
}

func (f *twoWindows) DragWindow(_ context.Context, w computer.Window, points []image.Point) error {
	if !f.titleBar {
		return errors.Join(computer.ErrInputNotSent, computer.ErrNotTitleBar)
	}
	f.windowRun++
	d := points[len(points)-1].Sub(points[0])
	f.window.X, f.window.Y = w.X+d.X, w.Y+d.Y
	return nil
}

func newTwoWindows() (*visionRuntime, *twoWindows) {
	v, scoped, grants := newScopedFixture()
	f := &twoWindows{scopedFixture: scoped}
	f.window = shellWindow("winword.exe", "A letter", "a")
	f.window.Bounds = computer.Bounds{X: 100, Y: 100, Width: 800, Height: 600}
	f.behind = shellWindow("mspaint.exe", "A drawing", "b")
	f.behind.Bounds = computer.Bounds{X: -1500, Y: 200, Width: 800, Height: 600}
	f.displays = []computer.Display{{ID: "laptop", Primary: true, Bounds: computer.Bounds{Width: 2560, Height: 1600}}, {ID: "left", Bounds: computer.Bounds{X: -1920, Y: 515, Width: 1920, Height: 1080}}, {ID: "top", Bounds: computer.Bounds{X: 200, Y: -1080, Width: 1920, Height: 1080}}}
	f.behind.Y = 600
	grants.granted[f.window.ScopeID], grants.granted[f.behind.ScopeID] = true, true
	v.backend = f
	return v, f
}

func runBehind(t *testing.T, v *visionRuntime, actions ...any) (map[string]any, []map[string]any) {
	t.Helper()
	args := v2Args(actions...)
	args["observe"] = map[string]any{"mode": "none"}
	return runV2Ctx(t, v.workContext(t.Context(), "desktop.use", args), v, args)
}

func TestBackgroundBatchStaysInItsWindow(t *testing.T) {
	v, f := newTwoWindows()
	drawing := map[string]any{"type": "background", "title": "drawing"}
	state, receipts := runBehind(t, v, drawing,
		map[string]any{"type": "stroke", "points": []any{[]any{-1400, 700}, []any{-1300, 760}, []any{-1200, 700}}},
		map[string]any{"type": "click", "x": -1400, "y": 700})
	if state["status"] != "ready" || strings.Join(f.events, ",") != "stroke,click (-1400,700)" {
		t.Fatalf("%v %v", f.events, state)
	}
	if behind := state["background"].(map[string]any); behind["took_front"] != false || behind["window_id"] != f.behind.WindowID {
		t.Fatal(behind)
	}
	if w := receipts[0]["window"].(map[string]any); w["title"] != "A drawing" {
		t.Fatal(w)
	}

	// A place in the window of the person belongs to nobody here.
	if state, _ = runBehind(t, v, drawing, map[string]any{"type": "click", "x": 200, "y": 200}); state["code"] != "TARGET_OUTSIDE_WINDOW" || len(f.events) != 2 {
		t.Fatal(state)
	}
	// Keys would go to the person's program, and opening something disturbs.
	for _, a := range []map[string]any{{"type": "key", "keys": "enter"}, {"type": "type", "text": "x"}, {"type": "open", "app": "cmd"}, {"type": "activate", "app": "cmd"}} {
		args := v2Args(drawing, a)
		if _, err := v.desktopUse(t.Context(), args); err == nil || !strings.Contains(err.Error(), "background") {
			t.Errorf("%v: %v", a, err)
		}
	}
	if _, err := v.desktopUse(t.Context(), v2Args(map[string]any{"type": "click", "x": 1, "y": 1}, drawing)); err == nil {
		t.Error("background after another step")
	}
	// No such window, and one that may not be controlled.
	if state, _ = runBehind(t, v, map[string]any{"type": "background", "title": "nowhere"}, map[string]any{"type": "click", "x": 1, "y": 1}); state["code"] != "APP_NOT_FOUND" {
		t.Fatal(state)
	}
	f.behind.Controllable, f.behind.Refusal = false, computer.RefusedPasswordManager
	if state, _ = runBehind(t, v, drawing, map[string]any{"type": "click", "x": -1400, "y": 700}); state["code"] != "UNCONTROLLABLE_WINDOW" || len(f.events) != 2 {
		t.Fatal(state)
	}
}

func TestBackgroundBatchStopsWhenTheProgramTakesTheFront(t *testing.T) {
	v, f := newTwoWindows()
	f.jumps = true
	state, receipts := runBehind(t, v, map[string]any{"type": "background", "title": "drawing"},
		map[string]any{"type": "click", "x": -1400, "y": 700}, map[string]any{"type": "click", "x": -1300, "y": 700})
	if state["code"] != "TOOK_FRONT" || receipts[2]["phase"] != phaseSkipped || len(f.events) != 1 || state["background"].(map[string]any)["took_front"] != true {
		t.Fatalf("%v %v", f.events, state)
	}
}

func TestMoveWindowBetweenDisplays(t *testing.T) {
	v, f := newTwoWindows()
	// From left to right: left (1), laptop (2), top (3).
	for _, c := range []struct {
		where any
		want  string
	}{{1, "left"}, {"right", "laptop"}, {"left", "left"}, {2, "laptop"}, {"above", "top"}, {"primary", "laptop"}, {"next", "top"}} {
		_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "move_window", "display": c.where}))
		if state["status"] != "ready" || f.placed.ID != c.want {
			t.Fatalf("%v: %s, want %s: %v", c.where, f.placed.ID, c.want, state)
		}
		if moved := receipts[0]["moved"].(map[string]any); moved["to"] != f.window.Bounds {
			t.Fatal(moved)
		}
	}
	for _, where := range []any{4, "below"} {
		f.window.X, f.window.Y = 100, 100
		if _, state, _ := runV2(t, v, v2Args(map[string]any{"type": "move_window", "display": where})); state["code"] != "NO_SUCH_DISPLAY" {
			t.Fatalf("%v: %v", where, state)
		}
	}
	if _, state, _ := runV2(t, v, v2Args(map[string]any{"type": "move_window", "at": []any{-1000, 100}})); state["code"] != "NO_SUCH_DISPLAY" {
		t.Fatal(state)
	}
	for _, bad := range []map[string]any{{}, {"display": "inside"}, {"display": 0}, {"at": []any{1}}, {"display": 1, "size": []any{10, 10}}} {
		bad["type"] = "move_window"
		if _, err := v.desktopUse(t.Context(), v2Args(bad)); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
	// The desktop itself stays where it is.
	f.window.ShellSurface = true
	if _, state, _ := runV2(t, v, v2Args(map[string]any{"type": "move_window", "display": 1})); state["code"] != "SCOPE_DENIED" {
		t.Fatal(state)
	}
}

func TestDragOutOfAWindowOnlyMovesTheWindow(t *testing.T) {
	v, f := newTwoWindows()
	f.hit = f.window
	out := map[string]any{"type": "drag", "from": []any{300, 110}, "to": []any{-1200, 700}}
	_, state, _ := runV2(t, v, v2Args(out))
	if state["code"] != "TARGET_OUTSIDE_WINDOW" || f.windowRun != 0 || state["input_dispatched"] != false {
		t.Fatal(state)
	}
	f.titleBar = true
	_, state, receipts := runV2(t, v, v2Args(out))
	if state["status"] != "ready" || f.window.X != -1400 || receipts[0]["window_drag"] != true || receipts[0]["moved"].(map[string]any)["to_display"] != 1 {
		t.Fatal(state)
	}
	// To a place that no display shows.
	if _, state, _ = runV2(t, v, v2Args(map[string]any{"type": "drag", "from": []any{-1300, 700}, "to": []any{-1300, 100}})); state["code"] != "TARGET_OUTSIDE_WINDOW" || f.windowRun != 1 {
		t.Fatal(state)
	}
}

func TestFillStroke(t *testing.T) {
	points := fillStroke([]image.Point{{X: 0, Y: 0}, {X: 100, Y: 0}, {X: 100, Y: 4}}, 64)
	for i := 1; i < len(points); i++ {
		if d := points[i].Sub(points[i-1]); d.X < 0 || d.X > 12 || d.Y > 12 {
			t.Fatal(points)
		}
	}
	if len(fillStroke([]image.Point{{X: 0, Y: 0}, {X: 9000, Y: 0}}, 64)) != 64 {
		t.Fatal("too many points")
	}
}

// coveredButton is a button of the drawing with the letter over it.
type coveredButton struct{ *twoWindows }

func (coveredButton) button() computer.Control {
	return computer.Control{ID: "new", Role: "button", Name: "New drawing", Bounds: image.Rect(-1400, 700, -1300, 730)}
}
func (f coveredButton) ControlsNamed(ctx context.Context, w computer.Window, _ string) ([]computer.Control, error) {
	if w.WindowID != f.behind.WindowID {
		return nil, errors.New("a look at the program of the person")
	}
	return []computer.Control{f.button()}, nil
}
func (coveredButton) ControlAt(context.Context, image.Point) (computer.Control, error) {
	return computer.Control{}, computer.ErrBehind
}
func (coveredButton) FocusedControl(context.Context) (computer.Control, error) {
	return computer.Control{}, computer.ErrUnavailable
}
func (f coveredButton) PressControl(_ context.Context, w computer.Window, c computer.Control) (string, error) {
	f.events = append(f.events, "press "+c.Name+" in "+w.Title)
	return "invoke", nil
}

func TestPressBehindAnotherProgram(t *testing.T) {
	v, f := newTwoWindows()
	v.backend = coveredButton{f}
	state, _ := runBehind(t, v, map[string]any{"type": "background", "title": "drawing"}, map[string]any{"type": "press", "text": "New drawing"})
	if state["status"] != "ready" || strings.Join(f.events, ",") != "press New drawing in A drawing" {
		t.Fatalf("%v %v", f.events, state)
	}
}
