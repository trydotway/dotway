package computer

import (
	"image"
	"testing"
)

func TestPlacedRect(t *testing.T) {
	// The displays of a real computer: a laptop at 150% and one at 100% on its left,
	// with a negative origin and another height.
	laptop, left := image.Rect(0, 0, 2560, 1554), image.Rect(-1920, 515, 0, 1557)
	pt := func(x, y int) *image.Point { p := image.Pt(x, y); return &p }
	for _, c := range []struct {
		name             string
		window, from, to image.Rectangle
		at, size         *image.Point
		want             image.Rectangle
	}{
		{"keeps its relative place", image.Rect(780, 277, 1780, 1277), laptop, left, nil, nil, image.Rect(-1460, 536, -460, 1536)},
		{"larger than the display", image.Rect(0, 0, 2560, 1554), laptop, left, nil, nil, left},
		{"and back", image.Rect(-1460, 515, -460, 1515), left, laptop, nil, nil, image.Rect(780, 0, 1780, 1000)},
		{"exact place and size", image.Rect(100, 100, 900, 700), laptop, left, pt(-1800, 600), pt(640, 480), image.Rect(-1800, 600, -1160, 1080)},
		{"a place beyond the edge", image.Rect(100, 100, 900, 700), laptop, left, pt(-300, 5000), nil, image.Rect(-800, 957, 0, 1557)},
		{"half outside before", image.Rect(-400, -50, 600, 750), laptop, left, nil, nil, image.Rect(-1920, 515, -920, 1315)},
	} {
		if got := placedRect(c.window, c.from, c.to, c.at, c.size); got != c.want || !got.In(c.to) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if !mostlyOn(image.Rect(-1920, 515, 640, 1557), left) || mostlyOn(image.Rect(-900, 600, 1000, 900), left) {
		t.Error("mostlyOn")
	}
}
