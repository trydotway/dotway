package computer

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"testing"
	"time"
)

func solid(r image.Rectangle, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return img
}

func TestScopeLayerHiddenOnlyWhenFullyCovered(t *testing.T) {
	region := image.Rect(0, 0, 100, 100)
	max := image.Rect(-9, -9, 109, 109)
	for _, tc := range []struct {
		name  string
		rect  image.Rectangle
		above []image.Rectangle
		want  bool
	}{
		{"nothing above", max, nil, false},
		{"same maximized window above", max, []image.Rectangle{max.Intersect(region)}, true},
		{"partly covered", image.Rect(0, 0, 100, 100), []image.Rectangle{image.Rect(0, 0, 60, 100)}, false},
		{"covered only by two pieces is kept", image.Rect(0, 0, 100, 100), []image.Rectangle{image.Rect(0, 0, 50, 100), image.Rect(50, 0, 100, 100)}, false},
		{"outside region", image.Rect(200, 200, 300, 300), nil, true},
		{"small popup over big window does not hide it", max, []image.Rectangle{image.Rect(10, 10, 25, 28)}, false},
	} {
		if got := scopeLayerHidden(tc.rect, region, tc.above); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Skipping a hidden layer must not change the composed frame.
func TestScopeOcclusionSkipIsOutputIdentical(t *testing.T) {
	region := image.Rect(0, 0, 80, 60)
	top := image.Rect(-9, -9, 89, 69)
	popup := image.Rect(5, 5, 20, 23)
	stack := []scopeLayer{
		{rect: popup, pixels: solid(popup, color.RGBA{255, 200, 0, 255})},
		{rect: top, pixels: solid(top, color.RGBA{20, 120, 60, 255})},
		{rect: top, pixels: solid(top, color.RGBA{200, 0, 0, 255})}, // hidden workbook
		{rect: top}, // hidden foreign window
	}
	full := compositeScoped(region, stack).(*image.RGBA)
	var kept []scopeLayer
	var covers []image.Rectangle
	for _, l := range stack {
		if scopeLayerHidden(l.rect, region, covers) {
			continue
		}
		covers = append(covers, l.rect.Intersect(region))
		kept = append(kept, l)
	}
	if len(kept) != 2 {
		t.Fatalf("kept %d layers, want popup and top window", len(kept))
	}
	if skipped := compositeScoped(region, kept).(*image.RGBA); !bytes.Equal(full.Pix, skipped.Pix) {
		t.Fatal("skipping hidden layers changed the frame")
	}
}

func TestScopedCaptureTimeoutIsTransientUnlessCallerExpired(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	bounded, cancelBounded := context.WithTimeout(parent, time.Millisecond)
	defer cancelBounded()
	<-bounded.Done()
	if err := scopedCaptureTimeout(parent, bounded); !errors.Is(err, ErrWindowChanging) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("internal bound: %v", err)
	}
	cancelParent()
	if err := scopedCaptureTimeout(parent, bounded); !errors.Is(err, context.Canceled) {
		t.Fatalf("caller cancellation must pass through: %v", err)
	}
	live, cancelLive := context.WithCancel(context.Background())
	defer cancelLive()
	if err := scopedCaptureTimeout(live, live); err != nil {
		t.Fatalf("no expiry reported %v", err)
	}
}
