//go:build linux && cgo && w12libwebp

package tools

import (
	"bytes"
	"fmt"
	"image"
	"sort"
	"testing"
	"time"

	xwebp "golang.org/x/image/webp"
)

func TestW12CGOLibWebP75MethodsFidelity(t *testing.T) {
	target := resizeArea(w12UIFixture(), 1280, 720)
	textRect := image.Rect(35, 190, 1000, 390)
	refEdge := edgeEnergy(target, textRect)
	for _, method := range []int{0, 1, 2, 3, 4, 5, 6} {
		t.Run(fmt.Sprintf("method-%d", method), func(t *testing.T) {
			raw, err := encodeW12CGOLibWebP(target, 75, method)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := xwebp.Decode(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			mae := imageMAE(target, decoded)
			edge := edgeEnergy(decoded, textRect) / refEdge
			t.Logf("method=%d bytes=%d MAE=%.2f edge=%.3f", method, len(raw), mae, edge)
			if mae > 20 || edge < 0.80 {
				t.Fatalf("method=%d fidelity failed: MAE=%.2f edge=%.3f", method, mae, edge)
			}
		})
	}
}

func BenchmarkW12CGOLibWebP75Methods1280(b *testing.B) {
	target := resizeArea(w12UIFixture(), 1280, 720)
	for _, method := range []int{0, 1, 2, 3, 4, 5, 6} {
		b.Run(fmt.Sprintf("method-%d", method), func(b *testing.B) {
			for range b.N {
				raw, err := encodeW12CGOLibWebP(target, 75, method)
				if err != nil {
					b.Fatal(err)
				}
				b.ReportMetric(float64(len(raw)), "bytes")
			}
		})
	}
}

func BenchmarkW12MatchedPipeline1280(b *testing.B) {
	source := w12UIFixture()
	for _, tc := range []struct {
		name string
		run  func(image.Image) ([]byte, error)
	}{
		{"png", func(img image.Image) ([]byte, error) {
			raw, _, err := encodeDesktopImageContext(b.Context(), img, "png", 100)
			return raw, err
		}},
		{"jpeg80", func(img image.Image) ([]byte, error) {
			raw, _, err := encodeDesktopImageContext(b.Context(), img, "jpeg", 80)
			return raw, err
		}},
		{"libwebp75-method1", func(img image.Image) ([]byte, error) {
			return encodeW12CGOLibWebP(img, 75, 1)
		}},
		{"libwebp75-method2", func(img image.Image) ([]byte, error) {
			return encodeW12CGOLibWebP(img, 75, 2)
		}},
		{"libwebp-near-lossless75-method3", func(img image.Image) ([]byte, error) {
			return encodeW12CGOLibWebPNearLossless(img, 75, 3)
		}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for range b.N {
				dw, dh := targetSize(source.Bounds().Dx(), source.Bounds().Dy(), 1280)
				img := resizeArea(source, dw, dh)
				if fingerprintDesktopImage(img) == "" {
					b.Fatal("empty fingerprint")
				}
				raw, err := tc.run(img)
				if err != nil {
					b.Fatal(err)
				}
				b.ReportMetric(float64(len(raw)), "bytes")
			}
		})
	}
}

func TestW12CGOLibWebPNearLossless75MethodsFidelity(t *testing.T) {
	target := resizeArea(w12UIFixture(), 1280, 720)
	textRect := image.Rect(35, 190, 1000, 390)
	refEdge := edgeEnergy(target, textRect)
	for _, method := range []int{0, 1, 2, 3, 4, 5, 6} {
		t.Run(fmt.Sprintf("method-%d", method), func(t *testing.T) {
			raw, err := encodeW12CGOLibWebPNearLossless(target, 75, method)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := xwebp.Decode(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			mae := imageMAE(target, decoded)
			edge := edgeEnergy(decoded, textRect) / refEdge
			t.Logf("near-lossless method=%d bytes=%d MAE=%.2f edge=%.3f", method, len(raw), mae, edge)
			if mae > 20 || edge < 0.80 {
				t.Fatalf("method=%d fidelity failed: MAE=%.2f edge=%.3f", method, mae, edge)
			}
		})
	}
}

func BenchmarkW12CGOLibWebPNearLossless75Methods1280(b *testing.B) {
	target := resizeArea(w12UIFixture(), 1280, 720)
	for _, method := range []int{0, 1, 2, 3, 4, 5, 6} {
		b.Run(fmt.Sprintf("method-%d", method), func(b *testing.B) {
			for range b.N {
				raw, err := encodeW12CGOLibWebPNearLossless(target, 75, method)
				if err != nil {
					b.Fatal(err)
				}
				b.ReportMetric(float64(len(raw)), "bytes")
			}
		})
	}
}

func TestW12CGOMatchedPipelineLatencyDistribution1280(t *testing.T) {
	source := w12UIFixture()
	type candidate struct {
		name string
		run  func(image.Image) ([]byte, error)
	}
	candidates := []candidate{
		{"png", func(img image.Image) ([]byte, error) {
			raw, _, err := encodeDesktopImageContext(t.Context(), img, "png", 100)
			return raw, err
		}},
		{"jpeg80", func(img image.Image) ([]byte, error) {
			raw, _, err := encodeDesktopImageContext(t.Context(), img, "jpeg", 80)
			return raw, err
		}},
		{"libwebp-lossy75-method1", func(img image.Image) ([]byte, error) {
			return encodeW12CGOLibWebP(img, 75, 1)
		}},
		{"libwebp-near-lossless75-method1", func(img image.Image) ([]byte, error) {
			return encodeW12CGOLibWebPNearLossless(img, 75, 1)
		}},
		{"libwebp-near-lossless75-method2", func(img image.Image) ([]byte, error) {
			return encodeW12CGOLibWebPNearLossless(img, 75, 2)
		}},
		{"libwebp-near-lossless75-method3", func(img image.Image) ([]byte, error) {
			return encodeW12CGOLibWebPNearLossless(img, 75, 3)
		}},
		{"libwebp-near-lossless75-method4", func(img image.Image) ([]byte, error) {
			return encodeW12CGOLibWebPNearLossless(img, 75, 4)
		}},
		{"libwebp-near-lossless75-method6", func(img image.Image) ([]byte, error) {
			return encodeW12CGOLibWebPNearLossless(img, 75, 6)
		}},
	}
	results := map[string]struct {
		p50, p95 time.Duration
		bytes    int
	}{}
	for _, tc := range candidates {
		t.Run(tc.name, func(t *testing.T) {
			run := func() (time.Duration, int) {
				start := time.Now()
				dw, dh := targetSize(source.Bounds().Dx(), source.Bounds().Dy(), 1280)
				img := resizeArea(source, dw, dh)
				if fingerprintDesktopImage(img) == "" {
					t.Fatal("empty fingerprint")
				}
				raw, err := tc.run(img)
				if err != nil {
					t.Fatal(err)
				}
				return time.Since(start), len(raw)
			}
			for range 5 {
				run()
			}
			const n = 40
			durations := make([]time.Duration, 0, n)
			size := 0
			for range n {
				d, bytes := run()
				durations = append(durations, d)
				size = bytes
			}
			sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
			p50 := durations[n/2]
			p95 := durations[(95*n+99)/100-1]
			results[tc.name] = struct {
				p50, p95 time.Duration
				bytes    int
			}{p50: p50, p95: p95, bytes: size}
			t.Logf("%s: bytes=%d p50=%.3fms p95=%.3fms", tc.name, size,
				float64(p50.Microseconds())/1000, float64(p95.Microseconds())/1000)
		})
	}
	jpeg := results["jpeg80"]
	bestName := ""
	var best struct {
		p50, p95 time.Duration
		bytes    int
	}
	for _, name := range []string{
		"libwebp-near-lossless75-method1",
		"libwebp-near-lossless75-method2",
		"libwebp-near-lossless75-method3",
		"libwebp-near-lossless75-method4",
		"libwebp-near-lossless75-method6",
	} {
		r := results[name]
		if bestName == "" || r.p95 < best.p95 {
			bestName, best = name, r
		}
	}
	if jpeg.p95 > 0 {
		regression := float64(best.p95-jpeg.p95) / float64(jpeg.p95)
		t.Logf("best NFR-18-qualified local candidate=%s bytes=%d p95=%.3fms; local-media p95 regression vs JPEG80 = %.2f%%; this is not end-to-end observation latency",
			bestName, best.bytes, float64(best.p95.Microseconds())/1000, regression*100)
	}
}
