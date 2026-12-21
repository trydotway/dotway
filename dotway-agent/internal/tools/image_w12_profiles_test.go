package tools

import (
	"bytes"
	"context"
	"image"
	"sort"
	"testing"
	"time"

	webp "github.com/mayahiro/go-webp"
	xwebp "golang.org/x/image/webp"
)

type w12WebPProfile struct {
	name string
	mode webp.Mode
}

var w12WebPProfiles = []w12WebPProfile{
	{name: "default", mode: webp.ModeDefault},
	{name: "fast", mode: webp.ModeFast},
	{name: "balanced", mode: webp.ModeBalanced},
	{name: "best", mode: webp.ModeBestCompression},
	{name: "low-memory", mode: webp.ModeLowMemory},
	{name: "near-lossless", mode: webp.ModeNearLossless},
	{name: "lossy-quality", mode: webp.ModeLossyQuality},
	{name: "auto", mode: webp.ModeAuto},
}

func encodeW12WebPProfile(ctx context.Context, img image.Image, quality int, mode webp.Mode) ([]byte, error) {
	var buf bytes.Buffer
	err := webp.EncodeContext(ctx, &buf, img, &webp.Options{
		Compression: webp.CompressionLossy,
		Quality:     quality,
		Mode:        mode,
	})
	return buf.Bytes(), err
}

func TestW12PureGoWebPProfiles75Fidelity(t *testing.T) {
	target := resizeArea(w12UIFixture(), 1440, 810)
	textRect := image.Rect(40, 220, 1100, 430)
	refEdge := edgeEnergy(target, textRect)
	for _, profile := range w12WebPProfiles {
		t.Run(profile.name, func(t *testing.T) {
			raw, err := encodeW12WebPProfile(t.Context(), target, 75, profile.mode)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := xwebp.Decode(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			mae := imageMAE(target, decoded)
			edgeRatio := edgeEnergy(decoded, textRect) / refEdge
			t.Logf("mode=%s bytes=%d MAE=%.2f edge-retention=%.3f", profile.name, len(raw), mae, edgeRatio)
			if mae > 20 || edgeRatio < 0.80 {
				t.Fatalf("mode=%s readability failed: MAE=%.2f edge-retention=%.3f", profile.name, mae, edgeRatio)
			}
		})
	}
}

func BenchmarkW12PureGoWebPProfiles75(b *testing.B) {
	source := w12UIFixture()
	target := resizeArea(source, 1440, 810)
	for _, profile := range w12WebPProfiles {
		b.Run(profile.name, func(b *testing.B) {
			var elapsed []time.Duration
			var sizes []int
			for range b.N {
				start := time.Now()
				raw, err := encodeW12WebPProfile(b.Context(), target, 75, profile.mode)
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
