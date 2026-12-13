package computer

import (
	"image"
	"slices"
	"testing"
)

func TestDXGISelectOutputsForSpanningWindows(t *testing.T) {
	left := image.Rect(0, 0, 1920, 1080)
	right := image.Rect(1920, 0, 4480, 1440)
	above := image.Rect(-1920, -1080, 0, 0)
	outputs := []image.Rectangle{left, right, above}
	for _, c := range []struct {
		name   string
		window image.Rectangle
		want   []int
		ok     bool
	}{
		{"one output", image.Rect(100, 100, 900, 700), []int{0}, true},
		{"spans two outputs", image.Rect(1500, 100, 2500, 700), []int{0, 1}, true},
		{"spans the diagonal seam", image.Rect(-100, -100, 100, 100), nil, false}, // part of it is off every output
		{"partly off screen", image.Rect(4000, 1000, 4600, 1300), nil, false},
		{"staggered gap below left", image.Rect(1800, 1000, 2000, 1200), nil, false},
		{"empty window", image.Rect(10, 10, 10, 10), nil, false},
	} {
		got, ok := dxgiSelectOutputs(c.window, outputs, dxgiMaxWatchedOutputs)
		if ok != c.ok || (ok && !slices.Equal(got, c.want)) {
			t.Fatalf("%s: got %v/%v, want %v/%v", c.name, got, ok, c.want, c.ok)
		}
	}
	// Cloned displays report identical rectangles: watch one of them.
	clone := []image.Rectangle{left, left}
	if got, ok := dxgiSelectOutputs(image.Rect(10, 10, 200, 200), clone, 4); !ok || !slices.Equal(got, []int{0}) {
		t.Fatalf("cloned output: %v/%v", got, ok)
	}
	// Partially overlapping outputs are ambiguous.
	overlap := []image.Rectangle{left, image.Rect(1000, 0, 2920, 1080)}
	if _, ok := dxgiSelectOutputs(image.Rect(900, 10, 1100, 200), overlap, 4); ok {
		t.Fatal("overlapping outputs accepted")
	}
	// More outputs than the bound fall back to hash settle.
	strip := []image.Rectangle{image.Rect(0, 0, 10, 10), image.Rect(10, 0, 20, 10), image.Rect(20, 0, 30, 10)}
	if _, ok := dxgiSelectOutputs(image.Rect(0, 0, 30, 10), strip, 2); ok {
		t.Fatal("window over more outputs than the bound accepted")
	}
	if got, ok := dxgiSelectOutputs(image.Rect(0, 0, 30, 10), strip, 3); !ok || len(got) != 3 {
		t.Fatalf("three-output strip: %v/%v", got, ok)
	}
}
