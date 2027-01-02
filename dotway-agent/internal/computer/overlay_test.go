package computer

import (
	"image"
	"image/color"
	"image/draw"
	"testing"
)

func TestOwnerOfPointFollowsTheWindowServer(t *testing.T) {
	screen := image.Rect(0, 0, 1440, 900)
	page := image.Rect(60, 40, 960, 820)
	list := []darwinCGWindow{
		{number: 21, pid: 2, layer: 23, bounds: screen}, // Notification Center
		{number: 25, pid: 3, layer: 20, bounds: screen}, // Dock
		{number: 180, pid: 5, bounds: page},
		{number: 74, pid: 6, bounds: screen},
	}
	for name, tc := range map[string]struct {
		taking uint32
		p      image.Point
		number uint32
		ok     bool
	}{
		"through clear windows":       {180, image.Pt(400, 400), 180, true},
		"the Dock itself":             {25, image.Pt(400, 860), 25, true},
		"no answer: the first":        {0, image.Pt(400, 400), 21, true},
		"a window not in the list":    {9, image.Pt(400, 400), 0, false},
		"a window that has moved":     {180, image.Pt(10, 10), 0, false},
		"the app behind keeps its id": {74, image.Pt(1200, 400), 74, true},
	} {
		got, ok := ownerOfPoint(list, tc.taking, tc.p)
		if ok != tc.ok || got.number != tc.number {
			t.Errorf("%s: %d %t", name, got.number, ok)
		}
	}
	if number, ok := windowOfApp(list, 180, 5, image.Pt(400, 400)); !ok || number != 180 {
		t.Error("the chosen app lost its window")
	}
	if _, ok := windowOfApp(list, 25, 5, image.Pt(400, 400)); ok {
		t.Error("a click of the Dock went to the chosen app")
	}
}

func TestClearOverlayNeverOpensAPasswordSurface(t *testing.T) {
	region := image.Rect(0, 0, 1000, 800)
	dock := darwinCGWindow{number: 1, pid: 2, layer: 20, bounds: region}
	if !clearOverlay(dock, region, region, darwinDockPath) {
		t.Error("the Dock hides the whole picture")
	}
	if clearOverlay(dock, image.Rect(0, 0, 100, 100), region, darwinDockPath) {
		t.Error("a small surface is not worth a second picture")
	}
	for _, path := range []string{"", "/System/Library/CoreServices/loginwindow.app/Contents/MacOS/loginwindow", "/x/SecurityAgent", "/x/universalAccessAuthWarn"} {
		if clearOverlay(dock, region, region, path) {
			t.Errorf("%q counts as clear", path)
		}
	}
	dock.layer = 0
	if clearOverlay(dock, region, region, "/Applications/Other.app/Contents/MacOS/Other") {
		t.Error("an ordinary window counts as clear")
	}
}

func TestCoveredPartsOfAnOverlay(t *testing.T) {
	overlay := image.NewRGBA(image.Rect(0, 0, 640, 400))
	if parts := coveredParts(overlay); len(parts) != 0 {
		t.Fatalf("a clear overlay covers %v", parts)
	}
	bar := image.Rect(160, 340, 480, 400)
	draw.Draw(overlay, bar, image.NewUniform(color.RGBA{200, 200, 200, 255}), image.Point{}, draw.Src)
	overlay.SetRGBA(5, 5, color.RGBA{0, 0, 0, overlayAlpha - 1}) // a shadow
	parts := coveredParts(overlay)
	if len(parts) != 1 || !bar.In(parts[0]) || !parts[0].In(bar.Inset(-overlayTile)) {
		t.Fatalf("the bar became %v", parts)
	}
	overlay.SetRGBA(639, 0, color.RGBA{1, 1, 1, 255})
	if parts = coveredParts(overlay); len(parts) != 2 {
		t.Fatalf("bar and banner became %v", parts)
	}
	// Every covered pixel lies in a part, also when there are too many of them.
	for y := 0; y < 400; y += 2 * overlayTile {
		for x := 0; x < 640; x += 2 * overlayTile {
			overlay.SetRGBA(x, y, color.RGBA{1, 1, 1, 255})
		}
	}
	if parts = coveredParts(overlay); len(parts) != 1 || parts[0] != overlay.Bounds() {
		t.Fatalf("a full overlay became %v", parts)
	}
}

// An overlay hides the page only where it is drawn, and none of its own pixels
// reach the picture of another app.
func TestOverlayMasksOnlyItsDrawnPart(t *testing.T) {
	region := image.Rect(100, 100, 420, 300)
	overlay := image.NewRGBA(image.Rect(0, 0, 320, 200))
	draw.Draw(overlay, image.Rect(0, 160, 320, 200), image.NewUniform(color.RGBA{250, 1, 2, 255}), image.Point{}, draw.Src)
	var layers []scopeLayer
	for _, part := range coveredParts(overlay) {
		layers = append(layers, scopeLayer{rect: part.Add(region.Min)})
	}
	green := color.RGBA{0, 200, 0, 255}
	layers = append(layers, scopeLayer{rect: region, pixels: solid(region, green)})
	got := compositeScoped(region, layers).(*image.RGBA)
	if got.RGBAAt(10, 10) != green {
		t.Errorf("the page is hidden: %v", got.RGBAAt(10, 10))
	}
	if got.RGBAAt(10, 190) != (color.RGBA{0, 0, 0, 255}) {
		t.Errorf("the overlay shows: %v", got.RGBAAt(10, 190))
	}
}
