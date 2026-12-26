//go:build linux && !android

package computer

import (
	"bytes"
	"image"
	"math/rand/v2"
	"testing"

	"github.com/jezek/xgb/xproto"
)

func decodeFixture(w, h int) (image.Rectangle, xproto.Format, xproto.VisualInfo, []byte) {
	random := rand.New(rand.NewPCG(1, 2))
	data := make([]byte, w*h*4)
	for i := range data {
		data[i] = byte(random.Uint32())
	}
	return image.Rect(0, 0, w, h), xproto.Format{Depth: 24, BitsPerPixel: 32, ScanlinePad: 32},
		xproto.VisualInfo{Class: xproto.VisualClassTrueColor, RedMask: 0xff0000, GreenMask: 0xff00, BlueMask: 0xff}, data
}

// TestDecodeXImageFastPathIsIdentical feeds the same colours in both byte
// orders: only the little-endian one takes the short path.
func TestDecodeXImageFastPathIsIdentical(t *testing.T) {
	rect, format, visual, little := decodeFixture(131, 77)
	big := make([]byte, len(little))
	for i := 0; i < len(little); i += 4 {
		big[i], big[i+1], big[i+2], big[i+3] = little[i+3], little[i+2], little[i+1], little[i]
	}
	fast, err := decodeXImage(t.Context(), rect, format, visual, xproto.ImageOrderLSBFirst, little, true)
	if err != nil {
		t.Fatal(err)
	}
	slow, err := decodeXImage(t.Context(), rect, format, visual, xproto.ImageOrderMSBFirst, big, true)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(fast.(*image.RGBA).Pix, slow.(*image.RGBA).Pix) {
		t.Fatal("the fast path changed the pixels")
	}
}

func BenchmarkDecodeXImage1440p(b *testing.B) {
	rect, format, visual, data := decodeFixture(2560, 1440)
	for range b.N {
		if _, err := decodeXImage(b.Context(), rect, format, visual, xproto.ImageOrderLSBFirst, data, true); err != nil {
			b.Fatal(err)
		}
	}
}
