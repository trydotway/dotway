package tools

import (
	"cmp"
	"errors"
	"fmt"
	"image"
	"slices"
	"strings"
	"time"

	"dotway.dev/agent/internal/computer"
)

// Windows move between displays in two ways (Spec 014, FR-014-030):
// "move_window" places a window without the pointer, and a "drag" that begins
// on a title bar may end on another display. Both concern only the window of the
// batch. The place comes from Windows, in physical pixels of all displays, so
// negative origins and different scales need no extra care.

func validateMoveWindow(a map[string]any) error {
	where := 0
	if raw, given := a["display"]; given {
		where++
		if name, ok := raw.(string); ok {
			if !slices.Contains(displayWords, name) {
				return errors.New("display is a number from desktop_capabilities or one of " + strings.Join(displayWords, ", "))
			}
		} else if _, err := v2Int(a, "display", 0, 1, 64); err != nil {
			return err
		}
	}
	if _, given := a["at"]; given {
		where++
		if _, err := parsePair(a["at"], "at"); err != nil {
			return err
		}
	}
	if where == 0 {
		return errors.New("move_window needs a display, or at [x, y] in screen pixels")
	}
	if raw, given := a["size"]; given {
		size, err := parsePair(raw, "size")
		if err != nil || size.X < 120 || size.Y < 80 || size.X > 16384 || size.Y > 16384 {
			return errors.New("size is [width, height] in screen pixels, at least 120 by 80")
		}
	}
	return nil
}

var displayWords = []string{"left", "right", "above", "below", "next", "primary"}

// numberedDisplays gives the displays the numbers that callers use: from left
// to right, then from top to bottom.
func numberedDisplays(displays []computer.Display) []computer.Display {
	out := slices.Clone(displays)
	slices.SortStableFunc(out, func(a, b computer.Display) int {
		return cmp.Or(cmp.Compare(a.X, b.X), cmp.Compare(a.Y, b.Y))
	})
	return out
}

func displayRect(d computer.Display) image.Rectangle {
	return image.Rect(d.X, d.Y, d.X+d.Width, d.Y+d.Height)
}

func windowRect(w computer.Window) image.Rectangle {
	return image.Rect(w.X, w.Y, w.X+w.Width, w.Y+w.Height)
}

// displayOf is the display that shows most of the rectangle, or -1.
func displayOf(displays []computer.Display, r image.Rectangle) int {
	best, most := -1, int64(0)
	for i, d := range displays {
		on := r.Intersect(displayRect(d))
		if area := int64(on.Dx()) * int64(on.Dy()); area > most {
			best, most = i, area
		}
	}
	return best
}

func chooseDisplay(displays []computer.Display, now int, want any) (int, error) {
	if len(displays) == 0 {
		return 0, computer.ErrUnavailable
	}
	word, named := want.(string)
	if !named {
		n, err := desktopInteger(map[string]any{"display": want}, "display")
		if err != nil || n < 1 || n > len(displays) {
			return 0, fmt.Errorf("there is no display %v; this computer has %d now", want, len(displays))
		}
		return n - 1, nil
	}
	switch word {
	case "primary":
		if i := slices.IndexFunc(displays, func(d computer.Display) bool { return d.Primary }); i >= 0 {
			return i, nil
		}
	case "next":
		if len(displays) > 1 {
			return (now + 1) % len(displays), nil
		}
	default:
		if now < 0 {
			break
		}
		from := displayRect(displays[now])
		best, nearest := -1, 0
		for i, d := range displays {
			r := displayRect(d)
			away := map[string]int{"left": from.Min.X - r.Max.X, "right": r.Min.X - from.Max.X, "above": from.Min.Y - r.Max.Y, "below": r.Min.Y - from.Max.Y}[word]
			// Displays touch each other, give or take a few pixels of rounding.
			if i != now && away >= -8 && (best < 0 || away < nearest) {
				best, nearest = i, away
			}
		}
		if best >= 0 {
			return best, nil
		}
	}
	return 0, fmt.Errorf("there is no display to choose with %q; this computer has %d now", word, len(displays))
}

func (r *v2Run) dispatchMoveWindow(i int, a map[string]any, started time.Time) bool {
	blocked := func(code string, err error) bool {
		r.stop(i, phaseBlocked, "blocked", code, err, started)
		return false
	}
	w, err := r.precheck()
	if err != nil {
		return r.blockedFromPrecheck(i, err, started, false)
	}
	placer, ok := r.v.backend.(computer.WindowPlacer)
	if !ok {
		return blocked("UNAVAILABLE", fmt.Errorf("%w: windows cannot be placed on this system", computer.ErrUnavailable))
	}
	if w.ShellSurface {
		return blocked("SCOPE_DENIED", errors.New("the desktop and the taskbar stay where they are"))
	}
	found, err := r.v.backend.Displays(r.ctx)
	if err != nil {
		return blocked("UNAVAILABLE", err)
	}
	displays := numberedDisplays(found)
	from := displayOf(displays, windowRect(w))
	var at, size *image.Point
	if raw, given := a["at"]; given {
		p, _ := parsePair(raw, "at")
		at = &p
	}
	if raw, given := a["size"]; given {
		p, _ := parsePair(raw, "size")
		size = &p
	}
	to := -1
	if want, given := a["display"]; given {
		if to, err = chooseDisplay(displays, from, want); err != nil {
			return blocked("NO_SUCH_DISPLAY", err)
		}
	} else if to = slices.IndexFunc(displays, func(d computer.Display) bool { return at.In(displayRect(d)) }); to < 0 {
		return blocked("NO_SUCH_DISPLAY", errors.New("no display shows this place"))
	}
	r.v.invalidateInputFrame()
	moved, err := placer.PlaceWindow(r.v.inputContext(r.ctx, w), w, displays[to], at, size)
	if errors.Is(err, computer.ErrInputNotSent) {
		return r.blockedFromPrecheck(i, err, started, false)
	}
	r.markEffect(i)
	if err != nil {
		r.stop(i, phaseUnknown, "outcome_unknown", desktopScopeCode(err, "WINDOW_NOT_MOVED"), err, started)
		return false
	}
	r.movedTo(i, w, moved, displays)
	return true
}

// movedTo continues in the same window at its new place.
func (r *v2Run) movedTo(i int, before, after computer.Window, displays []computer.Display) {
	r.v.invalidateFrame()
	r.adopt(after)
	r.baseline = settleSample{}
	rec := r.receipt(i)
	rec["moved"] = map[string]any{"from": before.Bounds, "to": after.Bounds,
		"from_display": displayOf(displays, windowRect(before)) + 1, "to_display": displayOf(displays, windowRect(after)) + 1}
}

// dragOut is a drag whose end lies outside the window. It is allowed only for
// the window itself, by its title bar.
func (r *v2Run) dragOut(i int, w computer.Window, points []image.Point, started time.Time) bool {
	refuse := func(why string) bool {
		r.stop(i, phaseBlocked, "blocked", "TARGET_OUTSIDE_WINDOW", errors.New(why), started)
		return false
	}
	const hint = `; to bring this window to another display use {"type": "move_window", "display": 2}`
	placer, ok := r.v.backend.(computer.WindowPlacer)
	if !ok || r.inBackground() || !desktopPointWithinWindow(points[0], &w) {
		return refuse("drag endpoints must be inside the in-scope window" + hint)
	}
	displays, err := r.v.backend.Displays(r.ctx)
	if err != nil {
		return r.blockedFromPrecheck(i, err, started, false)
	}
	displays = numberedDisplays(displays)
	if !pointOnDesktopDisplay(displays, points[len(points)-1]) {
		return refuse("the drag ends where no display is" + hint)
	}
	if err := r.v.checkScopedPointer(r.ctx, w, points[0]); err != nil {
		return r.blockedFromPrecheck(i, err, started, false)
	}
	r.v.invalidateInputFrame()
	err = placer.DragWindow(r.v.inputContext(r.ctx, w), w, points)
	if errors.Is(err, computer.ErrNotTitleBar) {
		return refuse(err.Error() + hint)
	}
	if errors.Is(err, computer.ErrInputNotSent) {
		return r.blockedFromPrecheck(i, err, started, false)
	}
	r.markDispatched(i)
	if err != nil {
		r.stop(i, phaseUnknown, "outcome_unknown", desktopScopeCode(err, "WINDOW_NOT_MOVED"), err, started)
		return false
	}
	after, err := r.v.scopedForeground(r.ctx)
	if err != nil || after.WindowID != w.WindowID {
		r.focusMoved(i, after, started)
		return false
	}
	r.receipt(i)["window_drag"] = true
	r.movedTo(i, w, after, displays)
	return true
}
