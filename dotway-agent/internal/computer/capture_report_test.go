package computer

import (
	"context"
	"image"
	"image/color"
	"testing"
)

// Geometry read from the live EgoLite window behind the build 770 evidence
// image: a separate GPU process draws the whole client area, so only the 11 px
// resize border on the second monitor (x < 0) kept real pixels.
func TestCaptureReportExplainsMaskedRenderer(t *testing.T) {
	window, renderer := image.Rect(-11, -11, 2571, 1565), image.Rect(0, 0, 2560, 1554)
	taskbar := image.Rect(0, 1554, 2560, 1600)
	region := image.Rect(-11, 0, 2560, 1565)
	pixels := solid(window, color.RGBA{32, 32, 32, 255})
	maskForeignWindows(pixels, window, []image.Rectangle{renderer})
	layers := []scopeLayer{{rect: taskbar}, {rect: window, pixels: pixels, masked: []image.Rectangle{renderer, renderer}}}
	report := reportScoped(region, layers)
	if report.Area != region.Dx()*region.Dy() || report.ChildSurface != 2560*1554 || report.Outside != 2560*11 {
		t.Fatalf("%+v", report)
	}
	assertReportMatchesFrame(t, region, layers)

	// With the renderer approved, the same window has no policy mask at all.
	layers[1] = scopeLayer{rect: window, pixels: solid(window, color.RGBA{32, 32, 32, 255})}
	if report = reportScoped(renderer, layers); report.ChildSurface != 0 || report.Outside != 0 {
		t.Fatalf("visible window reported as masked: %+v", report)
	}
}

func TestCaptureReportFollowsPaintingOrder(t *testing.T) {
	region := image.Rect(0, 0, 100, 80)
	app, popup := image.Rect(10, 10, 90, 70), image.Rect(20, 20, 50, 50)
	gray := color.RGBA{90, 90, 90, 255}
	for name, layers := range map[string][]scopeLayer{
		"nothing in scope":       {{rect: region}},
		"no window":              nil,
		"foreign above app":      {{rect: popup}, {rect: app, pixels: solid(app, gray)}},
		"app above foreign":      {{rect: app, pixels: solid(app, gray)}, {rect: region}},
		"dialog above its mask":  {{rect: popup, pixels: solid(popup, gray)}, masked(app, gray, image.Rect(15, 15, 60, 60))},
		"mask larger than app":   {masked(app, gray, image.Rect(-500, -500, 500, 500))},
		"mask beside the region": {masked(app, gray, image.Rect(200, 200, 300, 300))},
	} {
		t.Run(name, func(t *testing.T) { assertReportMatchesFrame(t, region, layers) })
	}
}

func masked(rect image.Rectangle, c color.RGBA, masks ...image.Rectangle) scopeLayer {
	img := solid(rect, c)
	maskForeignWindows(img, rect, masks)
	return scopeLayer{rect: rect, pixels: img, masked: masks}
}

// Every fixture window is gray, so black pixels are exactly the masked ones.
func assertReportMatchesFrame(t *testing.T, region image.Rectangle, layers []scopeLayer) {
	t.Helper()
	report := new(CaptureReport)
	recordCapture(WithCaptureReport(context.Background(), report), region, layers)
	frame := compositeScoped(region, layers).(*image.RGBA)
	black := 0
	for i := 0; i < len(frame.Pix); i += 4 {
		if frame.Pix[i] == 0 {
			black++
		}
	}
	if report.Outside+report.ChildSurface != black || report.Area != len(frame.Pix)/4 {
		t.Fatalf("%+v, frame has %d black pixels of %d", *report, black, len(frame.Pix)/4)
	}
}
