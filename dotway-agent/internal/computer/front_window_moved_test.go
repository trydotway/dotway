package computer

import (
	"image"
	"testing"
)

// While a window is dragged the app still names the old place. The window is
// known by the number it had at rest, and by nothing else.
func TestDraggedWindowIsKnownByItsNumber(t *testing.T) {
	old, now := image.Rect(96, 44, 996, 824), image.Rect(126, 47, 1026, 827)
	var w windowNumbers
	items := []darwinCGWindow{{number: 7, pid: 50, bounds: now, title: "page"}, {number: 8, pid: 50, bounds: image.Rect(0, 0, 10, 10)}}
	if _, err := matchDarwinWindow(items, 50, old, "page"); err == nil {
		t.Fatal("a window at another place was accepted without its number")
	}
	if _, ok := w.moved(items, 50, 99); ok {
		t.Fatal("an unknown window was accepted")
	}
	w.learn(50, 99, 7)
	if got, ok := w.moved(items, 50, 99); !ok || got.number != 7 || got.bounds != now {
		t.Fatal(got, ok)
	}
	for name, list := range map[string][]darwinCGWindow{
		"closed":          items[1:],
		"another program": {{number: 7, pid: 51, bounds: now}},
		"an overlay":      {{number: 7, pid: 50, layer: 25, bounds: now}},
	} {
		if _, ok := w.moved(list, 50, 99); ok {
			t.Error("accepted:", name)
		}
	}
	if _, ok := w.moved(items, 50, 98); ok {
		t.Error("the number was given to a sibling")
	}
}
