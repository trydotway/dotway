package desktopruntime

import (
	"fmt"
	"testing"
	"time"
)

func benchmarkFrame(b *testing.B, w, h int, format string) {
	now := time.Unix(100, 0)
	f := NativeFrame{
		TargetID: "bench", SessionGeneration: 1, TopologyGeneration: 1,
		Bounds: Rect{Width: w, Height: h},
		Width:  w, Height: h, Stride: w * 4,
		Pixels: make([]byte, w*h*4),
		Format: PixelRGBA8, ColorSpace: ColorSRGB, CapturedAt: now, Initialized: true,
	}
	for i := 0; i < len(f.Pixels); i += 4 {
		n := i / 4
		f.Pixels[i] = byte(n * 17)
		f.Pixels[i+1] = byte(n * 5)
		f.Pixels[i+2] = byte(n * 11)
		f.Pixels[i+3] = 255
	}
	out := Output{Format: format}
	if format == "jpeg" {
		out.Quality = 85
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(f.Pixels)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := ProcessNativeFrame(f, "bench", 1, 1, nil, out, 32<<20, now, time.Second)
		if err != nil {
			b.Fatal(err)
		}
		if len(got.Bytes) == 0 {
			b.Fatal("empty result")
		}
	}
}

func BenchmarkFramePipeline1080p(b *testing.B) {
	for _, format := range []string{"raw_rgba8", "jpeg", "png"} {
		b.Run(format, func(b *testing.B) { benchmarkFrame(b, 1920, 1080, format) })
	}
}

func BenchmarkFramePipelineLargeRaw(b *testing.B) {
	for _, s := range []struct{ w, h int }{{2560, 1440}, {3840, 2160}, {5120, 2880}} {
		b.Run(fmt.Sprintf("%dx%d", s.w, s.h), func(b *testing.B) {
			benchmarkFrame(b, s.w, s.h, "raw_rgba8")
		})
	}
}
