package tools

import (
	"context"
	"errors"
	"image"
	"strings"
	"time"

	"dotway.dev/agent/internal/computer"
)

// A batch that begins with "background" works in one window behind the one in
// front, while the person goes on in another program (Spec 014, FR-014-031).
// Everything after it uses the same code and the same checks as in front:
// computer.WithWorkWindow only changes which window the call is about.

type workErrorKey struct{}

// backgroundStep returns the first action if it chooses a work window.
func backgroundStep(name string, args map[string]any) map[string]any {
	if name != "desktop.use" {
		return nil
	}
	raw, _ := args["actions"].([]any)
	if len(raw) == 0 {
		return nil
	}
	first, _ := raw[0].(map[string]any)
	if kind, _ := first["type"].(string); kind != "background" {
		return nil
	}
	return first
}

// workContext finds the window before the badge appears, because the badge
// belongs on the display of that window.
func (v *visionRuntime) workContext(ctx context.Context, name string, args map[string]any) context.Context {
	step := backgroundStep(name, args)
	if step == nil {
		return ctx
	}
	w, err := v.findWorkWindow(ctx, step)
	if err != nil {
		return context.WithValue(ctx, workErrorKey{}, err)
	}
	return computer.WithWorkWindow(ctx, w.WindowID)
}

func (v *visionRuntime) findWorkWindow(ctx context.Context, step map[string]any) (computer.Window, error) {
	finder, ok := v.backend.(computer.WindowFinder)
	if !ok {
		return computer.Window{}, computer.ErrUnavailable
	}
	app, _ := step["app"].(string)
	id, _ := step["window_id"].(string)
	title, _ := step["title"].(string)
	w, err := finder.FindWindow(ctx, computer.AppTarget{App: app, WindowID: id}, title)
	if err != nil {
		return w, err
	}
	if w.ShellSurface {
		return w, computer.ErrScopeDenied
	}
	return w, v.checkScope(context.WithValue(ctx, desktopV2ScopeKey{}, true), w)
}

func validateBackground(a map[string]any) error {
	named := false
	for _, key := range []string{"app", "window_id", "title"} {
		raw, given := a[key]
		if !given {
			continue
		}
		s, ok := raw.(string)
		if !ok || strings.TrimSpace(s) == "" || len(s) > 256 || key == "window_id" && len(s) != 32 || key == "app" && strings.ContainsAny(s, "/\\:\x00") {
			return errors.New(key + " is not valid")
		}
		named = true
	}
	if !named {
		return errors.New("background needs an app, a title or a window_id from list_windows")
	}
	return nil
}

var notInBackground = map[string]string{
	"open": "it brings a window to the front", "activate": "it brings a window to the front",
	"key": "keys always go to the window in front; use press", "type": "keys always go to the window in front",
	"invoke": "use press",
}

func validateBackgroundBatch(actions []map[string]any) error {
	for i, a := range actions {
		kind, _ := a["type"].(string)
		if kind == "background" && i > 0 {
			return errors.New("background has to be the first step")
		}
		if why, no := notInBackground[kind]; no && actions[0]["type"] == "background" {
			return errors.New(kind + " does not work in a background window: " + why)
		}
	}
	return nil
}

// frontWindow is the window of the person, whatever this call works in.
func (v *visionRuntime) frontWindow(ctx context.Context) computer.Window {
	w, err := v.backend.ActiveWindow(computer.WithWorkWindow(ctx, ""))
	if err != nil {
		return computer.Window{}
	}
	return w
}

var errTookFront = errors.New("the program brought its window to the front, so nothing more was sent; the person may be disturbed")

// beginBackground starts a batch in the work window. The person's window is
// remembered to notice a program that jumps in front of it.
func (r *v2Run) beginBackground() bool {
	started := time.Now()
	if err, _ := r.ctx.Value(workErrorKey{}).(error); err != nil {
		code := desktopScopeCode(err, "OBSERVATION_FAILED")
		if errors.Is(err, computer.ErrAppNotFound) {
			code = "APP_NOT_FOUND"
		}
		r.stop(0, phaseBlocked, "blocked", code, err, started)
		return false
	}
	r.front = r.v.frontWindow(r.ctx)
	return true
}

func (r *v2Run) inBackground() bool { return computer.WorkWindow(r.ctx) != "" }

func (r *v2Run) frontKept(i int, started time.Time) bool {
	if !r.inBackground() || r.front.WindowID == r.scopeWin.WindowID {
		return true
	}
	if now := r.v.frontWindow(r.ctx); now.WindowID != "" && now.WindowID == r.scopeWin.WindowID {
		r.tookFront = true
		r.stop(i, phaseFocusMoved, "stopped", "TOOK_FRONT", errTookFront, started)
		return false
	}
	return true
}

func (r *v2Run) backgroundState() map[string]any {
	return map[string]any{
		"window_id": computer.WorkWindow(r.ctx), "took_front": r.tookFront, "pointer_used": false, "keyboard_used": false,
	}
}

// dispatchStroke draws along several points with the button down.
func (r *v2Run) dispatchStroke(i int, a map[string]any, started time.Time) bool {
	w, err := r.precheck()
	if err != nil {
		return r.blockedFromPrecheck(i, err, started, false)
	}
	raw, _ := a["points"].([]any)
	points := make([]image.Point, 0, len(raw))
	for _, item := range raw {
		p, _ := parsePair(item, "points")
		p, ok := r.resolvePoint(a, p, started, i)
		if !ok {
			return false
		}
		if err := r.v.checkScopedPointer(r.ctx, w, p); err != nil {
			return r.blockedFromPrecheck(i, err, started, false)
		}
		points = append(points, p)
	}
	delete(r.receipt(i), "screen_point")
	points = fillStroke(points, 64)
	r.v.invalidateInputFrame()
	if err := r.v.inputBackend().(computer.Drawer).Draw(r.v.inputContext(r.ctx, w), points); err != nil {
		if errors.Is(err, computer.ErrInputNotSent) {
			return r.blockedFromPrecheck(i, err, started, false)
		}
		r.markDispatched(i)
		r.stop(i, phaseUnknown, "outcome_unknown", desktopScopeCode(err, ctxCode(err)), err, started)
		return false
	}
	r.markDispatched(i)
	return true
}

// fillStroke adds points on the way, the most where the way is longest, so a
// program that draws dots and not lines leaves no gaps.
func fillStroke(points []image.Point, most int) []image.Point {
	for len(points) < most {
		at, longest := 0, 144 // 12 pixels squared
		for i := 1; i < len(points); i++ {
			d := points[i].Sub(points[i-1])
			if far := d.X*d.X + d.Y*d.Y; far > longest {
				at, longest = i, far
			}
		}
		if at == 0 {
			break
		}
		middle := points[at-1].Add(points[at]).Div(2)
		points = append(points[:at], append([]image.Point{middle}, points[at:]...)...)
	}
	return points
}
