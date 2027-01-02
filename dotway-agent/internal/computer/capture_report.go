package computer

import (
	"context"
	"image"
	"slices"
	"time"
)

// CaptureReport explains the opaque black parts of one scoped frame. It holds
// areas only, never pixels, titles, process names or window positions.
type CaptureReport struct {
	Area         int // every pixel in the captured region
	Outside      int // masked: no in-scope window is visible there
	ChildSurface int // masked: another process draws there inside an in-scope window

	// At is set by a backend that first has to wait for the person, as on
	// Wayland: the picture is taken long after the call began.
	At time.Time
	// Display is the place of the display that the person shared there.
	Display image.Rectangle
}

func reportCaptureDisplay(ctx context.Context, display image.Rectangle) {
	if requested := requestedCaptureReport(ctx); requested != nil {
		requested.Display = display
	}
}

func reportCaptureTime(ctx context.Context, at time.Time) {
	if requested := requestedCaptureReport(ctx); requested != nil {
		requested.At = at
	}
}

type captureReportKey struct{}

// WithCaptureReport asks CaptureScoped to fill report when it returns a frame.
func WithCaptureReport(ctx context.Context, report *CaptureReport) context.Context {
	return context.WithValue(ctx, captureReportKey{}, report)
}

func requestedCaptureReport(ctx context.Context) *CaptureReport {
	report, _ := ctx.Value(captureReportKey{}).(*CaptureReport)
	return report
}

// ReportCapture answers WithCaptureReport from a ScopedDesktop backend.
func ReportCapture(ctx context.Context, report CaptureReport) {
	if requested := requestedCaptureReport(ctx); requested != nil {
		*requested = report
	}
}

func recordCapture(ctx context.Context, region image.Rectangle, layers []scopeLayer) {
	if requestedCaptureReport(ctx) != nil {
		ReportCapture(ctx, reportScoped(region, layers))
	}
}

// reportScoped follows compositeScoped's painting order on a grid cut at the
// layer edges, so its areas match the returned frame exactly.
func reportScoped(region image.Rectangle, layers []scopeLayer) CaptureReport {
	const (
		outside = iota
		shown
		child
	)
	if region.Empty() {
		return CaptureReport{}
	}
	xs, ys := []int{region.Min.X, region.Max.X}, []int{region.Min.Y, region.Max.Y}
	cut := func(r image.Rectangle) {
		if r = r.Intersect(region); !r.Empty() {
			xs, ys = append(xs, r.Min.X, r.Max.X), append(ys, r.Min.Y, r.Max.Y)
		}
	}
	for _, layer := range layers {
		cut(layer.rect)
		for _, mask := range layer.masked {
			cut(mask.Intersect(layer.rect))
		}
	}
	slices.Sort(xs)
	slices.Sort(ys)
	xs, ys = slices.Compact(xs), slices.Compact(ys)
	columns := len(xs) - 1
	grid := make([]uint8, columns*(len(ys)-1))
	paint := func(r image.Rectangle, kind uint8) {
		if r = r.Intersect(region); r.Empty() {
			return
		}
		x0, _ := slices.BinarySearch(xs, r.Min.X)
		x1, _ := slices.BinarySearch(xs, r.Max.X)
		y0, _ := slices.BinarySearch(ys, r.Min.Y)
		y1, _ := slices.BinarySearch(ys, r.Max.Y)
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				grid[y*columns+x] = kind
			}
		}
	}
	for i := len(layers) - 1; i >= 0; i-- {
		layer := layers[i]
		if layer.pixels == nil {
			paint(layer.rect, outside)
			continue
		}
		paint(layer.rect, shown)
		for _, mask := range layer.masked {
			paint(mask.Intersect(layer.rect), child)
		}
	}
	report := CaptureReport{Area: region.Dx() * region.Dy()}
	for i, kind := range grid {
		area := (xs[i%columns+1] - xs[i%columns]) * (ys[i/columns+1] - ys[i/columns])
		switch kind {
		case outside:
			report.Outside += area
		case child:
			report.ChildSurface += area
		}
	}
	return report
}
