package tools

import (
	"bytes"
	"image"
	"testing"

	"dotway.dev/agent/internal/desktopruntime"
)

func TestUDRResizeAreaMatchesLegacyDesktopResize(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 137, 83))
	for y := 0; y < src.Rect.Dy(); y++ {
		for x := 0; x < src.Rect.Dx(); x++ {
			i := y*src.Stride + x*4
			src.Pix[i] = byte((x*13 + y*7) & 0xff)
			src.Pix[i+1] = byte((x*3 + y*19) & 0xff)
			src.Pix[i+2] = byte((x ^ y*5) & 0xff)
			src.Pix[i+3] = 255
		}
	}
	for _, size := range []struct{ w, h int }{
		{100, 61}, {53, 32}, {17, 10}, {137, 83},
	} {
		legacy := resizeArea(src, size.w, size.h)
		udr := desktopruntime.ResizeAreaForTest(src, size.w, size.h)
		if legacy.Rect != udr.Rect || legacy.Stride != udr.Stride || !bytes.Equal(legacy.Pix, udr.Pix) {
			t.Fatalf("%dx%d UDR resize diverged from legacy quality path", size.w, size.h)
		}
	}
}
