package computer

import (
	"errors"
	"image"
	"image/color"
	"testing"
)

func TestPrintWindowUnwrittenIsNotBlackSuccess(t *testing.T) {
	rect := image.Rect(-2, -3, 2, 1)
	src := make([]byte, rect.Dx()*rect.Dy()*4)
	initializePrintWindowDIB(src)
	if _, err := decodePrintWindowDIB(src, rect, nil, nil); !errors.Is(err, ErrCaptureInvalid) {
		t.Fatalf("untouched DIB: %v", err)
	}
	// A painted black frame is valid, even though every RGB component is zero.
	clear(src)
	img, err := decodePrintWindowDIB(src, rect, []image.Rectangle{rect}, nil)
	if err != nil || img.RGBAAt(0, 0) != (color.RGBA{0, 0, 0, 255}) {
		t.Fatalf("real black rejected: %v", err)
	}
	// An untouched approved pixel cannot be silently returned as black.
	src[0], src[1], src[2], src[3] = 0x37, 0xbe, 0x64, 0x9d
	if _, err := decodePrintWindowDIB(src, rect, []image.Rectangle{rect}, nil); !errors.Is(err, ErrCaptureInvalid) {
		t.Fatalf("unwritten renderer: %v", err)
	}
	// If policy masks the untouched pixel, it remains opaque black, never the sentinel.
	mask := image.Rect(-2, -3, -1, -2)
	img, err = decodePrintWindowDIB(src, rect, []image.Rectangle{rect}, []image.Rectangle{mask})
	if err != nil || img.RGBAAt(0, 0) != (color.RGBA{0, 0, 0, 255}) {
		t.Fatalf("policy mask: %v", err)
	}
}
