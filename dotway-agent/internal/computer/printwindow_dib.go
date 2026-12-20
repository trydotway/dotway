package computer

import (
	"fmt"
	"image"
)

// A success return from PrintWindow is not proof the DIB was rendered. Mark
// its private buffer with a non-black sentinel and never expose that marker.
// A real black pixel written by GDI differs from the sentinel.
func printWindowUnwritten(src []byte, i int) bool {
	return src[i] == 0x37 && src[i+1] == 0xbe && src[i+2] == 0x64 && src[i+3] == 0x9d
}

func initializePrintWindowDIB(src []byte) {
	for i := 0; i+3 < len(src); i += 4 {
		src[i], src[i+1], src[i+2], src[i+3] = 0x37, 0xbe, 0x64, 0x9d
	}
}

func decodePrintWindowDIB(src []byte, rect image.Rectangle, required, masks []image.Rectangle) (*image.RGBA, error) {
	if rect.Empty() || int64(rect.Dx())*int64(rect.Dy()) > MaxCapturePixels ||
		len(src) != rect.Dx()*rect.Dy()*4 {
		return nil, fmt.Errorf("%w: invalid PrintWindow DIB geometry", ErrCaptureInvalid)
	}
	out := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	painted := false
	for i := 0; i < len(src); i += 4 {
		out.Pix[i+3] = 255
		if printWindowUnwritten(src, i) {
			continue
		}
		painted = true
		out.Pix[i], out.Pix[i+1], out.Pix[i+2] = src[i+2], src[i+1], src[i]
	}
	if !painted {
		return nil, fmt.Errorf("%w: PrintWindow left the private DIB untouched", ErrCaptureInvalid)
	}
	// In the independently approved GPU renderer, undefined unmasked pixels
	// are a failed capture, not successful black output. Masked areas remain
	// intentionally black. Do not apply a brightness heuristic to real pixels.
	for _, region := range required {
		visible := region.Intersect(rect)
		for y := visible.Min.Y; y < visible.Max.Y; y++ {
			for x := visible.Min.X; x < visible.Max.X; x++ {
				i := ((y-rect.Min.Y)*rect.Dx() + x - rect.Min.X) * 4
				if !printWindowUnwritten(src, i) {
					continue
				}
				masked := false
				for _, mask := range masks {
					if image.Pt(x, y).In(mask) {
						masked = true
						break
					}
				}
				if !masked {
					return nil, fmt.Errorf("%w: PrintWindow left approved renderer content unwritten", ErrCaptureInvalid)
				}
			}
		}
	}
	return out, nil
}
