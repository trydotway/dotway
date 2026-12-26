package tools

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"sort"
	"testing"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
	xwebp "golang.org/x/image/webp"
)

func w12UIFixture() image.Image {
	im := image.NewRGBA(image.Rect(0, 0, 2560, 1440))
	draw.Draw(im, im.Bounds(), &image.Uniform{C: color.RGBA{R: 246, G: 247, B: 249, A: 255}}, image.Point{}, draw.Src)
	for i := 0; i < 8; i++ {
		r := image.Rect(80+i*280, 180, 300+i*280, 310)
		draw.Draw(im, r, &image.Uniform{C: color.RGBA{R: uint8(25 + i*18), G: uint8(70 + i*12), B: uint8(120 + i*8), A: 255}}, image.Point{}, draw.Src)
	}
	draw.Draw(im, image.Rect(80, 380, 2480, 1120), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	d := &font.Drawer{
		Dst: im, Src: image.Black, Face: basicfont.Face7x13,
		Dot: fixed.P(110, 450),
	}
	for _, line := range []string{
		"DOTWAY COMPUTER USE - UI READABILITY FIXTURE",
		"Small text: File Edit View Window Help 1234567890",
		"Controls: Stop  Save  Cancel  Apply  Search  Settings",
		"Thin strokes: ||||||||||  ..........  ----------",
	} {
		d.DrawString(line)
		d.Dot.Y += fixed.I(42)
	}
	for x := 100; x < 2460; x += 8 {
		im.SetRGBA(x, 760, color.RGBA{20, 20, 20, 255})
		im.SetRGBA(x, 761, color.RGBA{20, 20, 20, 255})
	}
	return im
}

func imageMAE(a, b image.Image) float64 {
	ab, bb := a.Bounds(), b.Bounds()
	if ab.Size() != bb.Size() {
		return 255
	}
	var total uint64
	var n uint64
	for y := 0; y < ab.Dy(); y++ {
		for x := 0; x < ab.Dx(); x++ {
			ar, ag, abv, _ := a.At(ab.Min.X+x, ab.Min.Y+y).RGBA()
			br, bg, bbv, _ := b.At(bb.Min.X+x, bb.Min.Y+y).RGBA()
			total += uint64(absInt(int(ar>>8)-int(br>>8)) + absInt(int(ag>>8)-int(bg>>8)) + absInt(int(abv>>8)-int(bbv>>8)))
			n += 3
		}
	}
	return float64(total) / float64(n)
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func edgeEnergy(img image.Image, rect image.Rectangle) float64 {
	rect = rect.Intersect(img.Bounds())
	if rect.Dx() < 2 || rect.Dy() < 2 {
		return 0
	}
	luma := func(c color.Color) int {
		r, g, b, _ := c.RGBA()
		return (299*int(r>>8) + 587*int(g>>8) + 114*int(b>>8)) / 1000
	}
	var total int64
	var n int64
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X + 1; x < rect.Max.X; x++ {
			total += int64(absInt(luma(img.At(x, y)) - luma(img.At(x-1, y))))
			n++
		}
	}
	return float64(total) / float64(n)
}

func TestW12ImageProfileWebPResizeAndReadability(t *testing.T) {
	source := w12UIFixture()
	target := resizeArea(source, 1280, 720)
	pngBytes, _, err := encodeDesktopImageContext(context.Background(), target, "png", 100)
	if err != nil {
		t.Fatal(err)
	}
	jpegBytes, _, err := encodeDesktopImageContext(context.Background(), target, "jpeg", 80)
	if err != nil {
		t.Fatal(err)
	}
	textRect := image.Rect(35, 190, 1000, 390)
	referenceEdge := edgeEnergy(target, textRect)
	for _, quality := range []int{75, 80} {
		webpBytes, mime, err := encodeDesktopImageContext(context.Background(), target, "webp", quality)
		if err != nil {
			t.Fatal(err)
		}
		if mime != "image/webp" {
			t.Fatalf("quality=%d mime=%q", quality, mime)
		}
		decoded, err := xwebp.Decode(bytes.NewReader(webpBytes))
		if err != nil {
			t.Fatal(err)
		}
		if decoded.Bounds().Size() != image.Pt(1280, 720) {
			t.Fatalf("quality=%d decoded WebP=%v", quality, decoded.Bounds())
		}
		mae := imageMAE(target, decoded)
		webpEdge := edgeEnergy(decoded, textRect)
		edgeRatio := 0.0
		if referenceEdge > 0 {
			edgeRatio = webpEdge / referenceEdge
		}
		t.Logf("W12 UI fixture quality=%d: PNG1280=%d JPEG80-1280=%d WebP1280=%d; decoded MAE=%.2f edge-retention=%.3f", quality, len(pngBytes), len(jpegBytes), len(webpBytes), mae, edgeRatio)
		if mae > 20 || edgeRatio < 0.80 {
			t.Fatalf("WebP UI readability failed at quality=%d: MAE=%.2f edge-retention=%.3f", quality, mae, edgeRatio)
		}
		pngReduction := 1 - float64(len(webpBytes))/float64(len(pngBytes))
		jpegReduction := 1 - float64(len(webpBytes))/float64(len(jpegBytes))
		if quality == 75 {
			if len(webpBytes) >= len(pngBytes) {
				t.Fatalf("selected quality=%d WebP=%d bytes did not reduce matched PNG=%d", quality, len(webpBytes), len(pngBytes))
			}
			if jpegReduction < 0.50 {
				t.Fatalf("selected quality=%d WebP reduction vs matched JPEG is %.2f%%, want >=50%%", quality, jpegReduction*100)
			}
		}
		if pngReduction < 0.70 {
			t.Logf("NFR-009-18 MISS quality=%d: matched PNG reduction %.2f%% < 70%% (WebP=%d PNG=%d)", quality, pngReduction*100, len(webpBytes), len(pngBytes))
		}
	}
}

// The default desktop_use picture has to pass the same gate as WebP 75.
func TestDesktopUseDefaultPictureReadability(t *testing.T) {
	target := resizeArea(w12UIFixture(), v2DefaultMaxEdge, 720)
	raw, mime, err := encodeDesktopImage(target, v2DefaultFormat, 80)
	if err != nil || mime != "image/jpeg" {
		t.Fatalf("%s, %v", mime, err)
	}
	webp, _, err := encodeDesktopImage(target, "webp", 75)
	if err != nil {
		t.Fatal(err)
	}
	decoded, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	webpDecoded, err := xwebp.Decode(bytes.NewReader(webp))
	if err != nil {
		t.Fatal(err)
	}
	textRect := image.Rect(35, 190, 1000, 390)
	reference := edgeEnergy(target, textRect)
	mae, edges := imageMAE(target, decoded), edgeEnergy(decoded, textRect)/reference
	t.Logf("JPEG80 %d bytes, MAE %.2f, edges kept %.3f; WebP75 %d bytes, MAE %.2f, edges kept %.3f", len(raw), mae, edges,
		len(webp), imageMAE(target, webpDecoded), edgeEnergy(webpDecoded, textRect)/reference)
	if mae > 20 || edges < 0.80 {
		t.Fatalf("the default picture is not readable: MAE %.2f, edges kept %.3f", mae, edges)
	}
}

func BenchmarkW12ImagePipeline(b *testing.B) {
	source := w12UIFixture()
	target := resizeArea(source, 1280, 720)
	cases := []struct {
		name    string
		img     image.Image
		format  string
		quality int
	}{
		{"PNG-1280", target, "png", 100},
		{"JPEG80-1280", target, "jpeg", 80},
		{"WebP75-1280", target, "webp", 75},
		{"WebP80-1280", target, "webp", 80},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			var sizes []int
			var elapsed []time.Duration
			for range b.N {
				start := time.Now()
				raw, _, err := encodeDesktopImageContext(b.Context(), tc.img, tc.format, tc.quality)
				if err != nil {
					b.Fatal(err)
				}
				elapsed = append(elapsed, time.Since(start))
				sizes = append(sizes, len(raw))
			}
			if len(elapsed) > 0 {
				sort.Slice(elapsed, func(i, j int) bool { return elapsed[i] < elapsed[j] })
				sort.Ints(sizes)
				b.ReportMetric(float64(elapsed[len(elapsed)/2].Microseconds())/1000, "p50-ms")
				b.ReportMetric(float64(sizes[len(sizes)/2]), "bytes")
			}
		})
	}
}

func BenchmarkW12LLMPipelineEndToEnd(b *testing.B) {
	source := w12UIFixture()
	cases := []struct {
		name    string
		format  string
		quality int
	}{
		{"PNG-1280", "png", 100},
		{"JPEG80-1280", "jpeg", 80},
		{"WebP75-1280", "webp", 75},
		{"WebP80-1280", "webp", 80},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			var sizes []int
			var elapsed []time.Duration
			for range b.N {
				start := time.Now()
				dw, dh := targetSize(source.Bounds().Dx(), source.Bounds().Dy(), 1280)
				img := resizeArea(source, dw, dh)
				if fingerprintDesktopImage(img) == "" {
					b.Fatal("empty frame fingerprint")
				}
				raw, _, err := encodeDesktopImageContext(b.Context(), img, tc.format, tc.quality)
				if err != nil {
					b.Fatal(err)
				}
				elapsed = append(elapsed, time.Since(start))
				sizes = append(sizes, len(raw))
			}
			if len(elapsed) > 0 {
				sort.Slice(elapsed, func(i, j int) bool { return elapsed[i] < elapsed[j] })
				sort.Ints(sizes)
				b.ReportMetric(float64(elapsed[len(elapsed)/2].Microseconds())/1000, "pipeline-p50-ms")
				b.ReportMetric(float64(sizes[len(sizes)/2]), "bytes")
			}
		})
	}
}
