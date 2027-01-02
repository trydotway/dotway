package tools

import (
	"errors"
	"image"
	"strings"
	"testing"
)

// A press on the title bar moves the window along with the pointer. The same
// window at another place may end the stroke; any other change stops it, and
// nothing but a stroke goes on.
func TestStrokeMayMoveItsWindow(t *testing.T) {
	v, f, g := newScopedFixture()
	g.granted[f.window.ScopeID] = true
	start := f.window
	p := image.Pt(start.X+20, start.Y+10)
	check := func(stroke bool) error { return v.checkInputNow(t.Context(), start, &p, stroke) }
	if err := check(true); err != nil {
		t.Fatal("at rest:", err)
	}
	f.window.X += 30
	f.window.Y += 3
	if err := check(true); err != nil {
		t.Fatal("moved along:", err)
	}
	if err := check(false); !errors.Is(err, errDesktopFocusChanged) {
		t.Fatal("a click went to a window that moved:", err)
	}
	away := image.Pt(1<<20, 1<<20)
	if err := v.checkInputNow(t.Context(), start, &away, true); !errors.Is(err, errOutsideDisplay) {
		t.Fatal("off the display:", err)
	}
	moved := f.window
	f.window.Width += 5
	if err := check(true); !errors.Is(err, errDesktopFocusChanged) {
		t.Fatal("another size:", err)
	}
	f.window = moved
	f.window.WindowID = strings.Repeat("e", 32)
	if err := check(true); !errors.Is(err, errDesktopFocusChanged) {
		t.Fatal("another window:", err)
	}
}
