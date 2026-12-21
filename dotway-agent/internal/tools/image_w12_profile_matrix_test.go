package tools

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"testing"

	webp "github.com/mayahiro/go-webp"
	xwebp "golang.org/x/image/webp"
)

func TestW12LLMProfileMatrixMatchedDimensions(t *testing.T) {
	source := w12UIFixture()
	for _, edge := range []int{1280, 1360, 1440, 1568} {
		t.Run(fmt.Sprintf("edge-%d", edge), func(t *testing.T) {
			dw, dh := targetSize(source.Bounds().Dx(), source.Bounds().Dy(), edge)
			target := resizeArea(source, dw, dh)
			pngRaw, _, err := encodeDesktopImageContext(context.Background(), target, "png", 100)
			if err != nil {
				t.Fatal(err)
			}
			jpegRaw, _, err := encodeDesktopImageContext(context.Background(), target, "jpeg", 80)
			if err != nil {
				t.Fatal(err)
			}
			webpRaw, _, err := encodeDesktopImageContext(context.Background(), target, "webp", 75)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := xwebp.Decode(bytes.NewReader(webpRaw))
			if err != nil {
				t.Fatal(err)
			}
			textRect := image.Rect(35, 190, min(dw-1, 1000), min(dh-1, 390))
			refEdge := edgeEnergy(target, textRect)
			edgeRatio := 0.0
			if refEdge > 0 {
				edgeRatio = edgeEnergy(decoded, textRect) / refEdge
			}
			mae := imageMAE(target, decoded)
			pngReduction := 1 - float64(len(webpRaw))/float64(len(pngRaw))
			jpegReduction := 1 - float64(len(webpRaw))/float64(len(jpegRaw))
			t.Logf("edge=%d dims=%dx%d png=%d jpeg80=%d webp75=%d png_reduction=%.2f%% jpeg_reduction=%.2f%% MAE=%.2f edge=%.3f",
				edge, dw, dh, len(pngRaw), len(jpegRaw), len(webpRaw), pngReduction*100, jpegReduction*100, mae, edgeRatio)
			if mae > 20 || edgeRatio < 0.80 {
				t.Fatalf("edge=%d failed fidelity: MAE=%.2f edge=%.3f", edge, mae, edgeRatio)
			}
			if jpegReduction < 0.50 {
				t.Fatalf("edge=%d missed >=50%% JPEG reduction: %.2f%%", edge, jpegReduction*100)
			}
			if pngReduction < 0.70 {
				t.Logf("NFR-009-18 MISS edge=%d: PNG reduction %.2f%% < 70%%", edge, pngReduction*100)
			}
		})
	}
}

func BenchmarkW12ProfileEdgesWebP75(b *testing.B) {
	source := w12UIFixture()
	for _, edge := range []int{1280, 1440, 1568} {
		b.Run(fmt.Sprintf("edge-%d", edge), func(b *testing.B) {
			for range b.N {
				dw, dh := targetSize(source.Bounds().Dx(), source.Bounds().Dy(), edge)
				img := resizeArea(source, dw, dh)
				if fingerprintDesktopImage(img) == "" {
					b.Fatal("empty fingerprint")
				}
				raw, _, err := encodeDesktopImageContext(b.Context(), img, "webp", 75)
				if err != nil {
					b.Fatal(err)
				}
				b.ReportMetric(float64(len(raw)), "bytes")
			}
		})
	}
}

func TestW12NearLossless75MatchedMatrix(t *testing.T) {
	source := w12UIFixture()
	for _, edge := range []int{1280, 1360, 1440, 1568} {
		t.Run(fmt.Sprintf("edge-%d", edge), func(t *testing.T) {
			dw, dh := targetSize(source.Bounds().Dx(), source.Bounds().Dy(), edge)
			target := resizeArea(source, dw, dh)
			pngRaw, _, err := encodeDesktopImageContext(t.Context(), target, "png", 100)
			if err != nil {
				t.Fatal(err)
			}
			jpegRaw, _, err := encodeDesktopImageContext(t.Context(), target, "jpeg", 80)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := encodeW12WebPProfile(t.Context(), target, 75, webp.ModeNearLossless)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := xwebp.Decode(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			mae := imageMAE(target, decoded)
			textRect := image.Rect(35, 190, min(dw-1, 1000), min(dh-1, 390))
			refEdge := edgeEnergy(target, textRect)
			edgeRatio := 0.0
			if refEdge > 0 {
				edgeRatio = edgeEnergy(decoded, textRect) / refEdge
			}
			pngReduction := 1 - float64(len(raw))/float64(len(pngRaw))
			jpegReduction := 1 - float64(len(raw))/float64(len(jpegRaw))
			t.Logf("near-lossless edge=%d dims=%dx%d png=%d jpeg=%d webp=%d png_reduction=%.2f%% jpeg_reduction=%.2f%% MAE=%.2f edge=%.3f",
				edge, dw, dh, len(pngRaw), len(jpegRaw), len(raw), pngReduction*100, jpegReduction*100, mae, edgeRatio)
			if mae > 20 || edgeRatio < 0.80 {
				t.Fatalf("edge=%d fidelity failed", edge)
			}
		})
	}
}
