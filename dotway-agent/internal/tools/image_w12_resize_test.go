package tools

import (
	"bytes"
	"image"
	"sort"
	"testing"
	"time"

	xdraw "golang.org/x/image/draw"
)

func resizeXImage(src image.Image, dw, dh int, scaler xdraw.Scaler) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	scaler.Scale(out, out.Bounds(), src, src.Bounds(), xdraw.Src, nil)
	return out
}

func TestW12ResizeCandidatesSameDimensionsAndFidelity(t *testing.T) {
	source := w12UIFixture()
	reference := resizeArea(source, 1440, 810)
	textRect := image.Rect(40, 220, 1100, 430)
	refEdge := edgeEnergy(reference, textRect)
	for _, tc := range []struct {
		name   string
		scaler xdraw.Scaler
	}{
		{"approx-bilinear", xdraw.ApproxBiLinear},
		{"bilinear", xdraw.BiLinear},
		{"catmull-rom", xdraw.CatmullRom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := resizeXImage(source, 1440, 810, tc.scaler)
			mae := imageMAE(reference, got)
			edgeRatio := edgeEnergy(got, textRect) / refEdge
			t.Logf("resize=%s MAE-vs-area=%.2f edge-vs-area=%.3f", tc.name, mae, edgeRatio)
			if got.Bounds().Size() != image.Pt(1440, 810) {
				t.Fatalf("resize dimensions=%v", got.Bounds())
			}
			if mae > 8 || edgeRatio < 0.80 {
				t.Fatalf("resize=%s failed UI fidelity guard: MAE=%.2f edge=%.3f", tc.name, mae, edgeRatio)
			}
		})
	}
}

func BenchmarkW12ResizeCandidates1440(b *testing.B) {
	source := w12UIFixture()
	for _, tc := range []struct {
		name string
		run  func() image.Image
	}{
		{"area", func() image.Image { return resizeArea(source, 1440, 810) }},
		{"approx-bilinear", func() image.Image { return resizeXImage(source, 1440, 810, xdraw.ApproxBiLinear) }},
		{"bilinear", func() image.Image { return resizeXImage(source, 1440, 810, xdraw.BiLinear) }},
		{"catmull-rom", func() image.Image { return resizeXImage(source, 1440, 810, xdraw.CatmullRom) }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var elapsed []time.Duration
			for range b.N {
				start := time.Now()
				if tc.run() == nil {
					b.Fatal("nil resize")
				}
				elapsed = append(elapsed, time.Since(start))
			}
			sort.Slice(elapsed, func(i, j int) bool { return elapsed[i] < elapsed[j] })
			b.ReportMetric(float64(elapsed[len(elapsed)/2].Microseconds())/1000, "p50-ms")
		})
	}
}

func TestW12IntegerAreaFastPathMatchesGenericPixels(t *testing.T) {
	source := toRGBA(w12UIFixture())
	fast := resizeArea(source, 1280, 720)
	generic := resizeAreaGeneric(source, 1280, 720)
	if fast.Bounds() != generic.Bounds() || !bytes.Equal(fast.Pix, generic.Pix) {
		t.Fatal("integer area fast path changed resize pixels")
	}
}

func BenchmarkW12ResizeIntegerFastPath1280(b *testing.B) {
	source := toRGBA(w12UIFixture())
	for _, tc := range []struct {
		name string
		run  func() *image.RGBA
	}{
		{"integer-2x", func() *image.RGBA { return resizeAreaInteger(source, 1280, 720, 2, 2) }},
		{"generic-area", func() *image.RGBA { return resizeAreaGeneric(source, 1280, 720) }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for range b.N {
				if tc.run() == nil {
					b.Fatal("nil resize")
				}
			}
		})
	}
}
