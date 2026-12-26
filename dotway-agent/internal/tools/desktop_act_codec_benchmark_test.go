package tools

import (
	"image"
	"testing"
)

// benchmarkUIFrame draws a deterministic 2560x1440 frame that resembles an
// application window: flat panels, thin strokes and small glyph-like marks.
func benchmarkUIFrame(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	seed := uint32(1)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*img.Stride + x*4
			c := [3]uint8{246, 247, 249}
			switch {
			case y < 72:
				c = [3]uint8{32, 38, 52}
			case x < 340:
				c = [3]uint8{230, 233, 240}
			}
			if y%28 > 8 && y%28 < 20 && x%11 < 8 && y > 90 {
				seed = seed*1664525 + 1013904223
				if seed>>30 == 0 {
					c = [3]uint8{40, 44, 52}
				}
			}
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c[0], c[1], c[2], 255
		}
	}
	return img
}

// BenchmarkDesktopObservationProfiles compares the local cost of a desktop_use
// picture (1280 px, JPEG 80), the one before OD-014-02 (WebP 75) and the
// OpenSky one (1440 px, JPEG 78).
func BenchmarkDesktopObservationProfiles(b *testing.B) {
	for _, size := range []struct {
		name string
		w, h int
	}{{"1080p", 1920, 1080}, {"1440p", 2560, 1440}, {"2160p", 3840, 2160}} {
		src := benchmarkUIFrame(size.w, size.h)
		for _, p := range []struct {
			name, format  string
			edge, quality int
		}{{"webp75-1280", "webp", 1280, 75}, {"dotway-jpeg80-1280", "jpeg", 1280, 80}, {"opensky-jpeg78-1440", "jpeg", 1440, 78}} {
			b.Run(size.name+"/"+p.name, func(b *testing.B) {
				var bytes int
				for range b.N {
					dw, dh := targetSize(size.w, size.h, p.edge)
					raw, _, err := encodeDesktopImage(resizeArea(src, dw, dh), p.format, p.quality)
					if err != nil {
						b.Fatal(err)
					}
					bytes = len(raw)
				}
				b.ReportMetric(float64(bytes), "encoded_bytes")
			})
		}
	}
}
