package computer

import (
	"encoding/binary"
	"fmt"
	"image"
)

const (
	dxgiRotationUnspecified = 0
	dxgiRotationIdentity    = 1
	dxgiRotation90          = 2
	dxgiRotation180         = 3
	dxgiRotation270         = 4
)

// dxgiTextureRegion maps a region of the desktop-oriented output to the
// unrotated Desktop Duplication surface, whose size is texture. Reading back
// only that part keeps the transfer small and leaves other pixels on the GPU.
func dxgiTextureRegion(local image.Rectangle, texture image.Point, rotation uint32) (image.Rectangle, bool) {
	var r image.Rectangle
	switch rotation {
	case dxgiRotationUnspecified, dxgiRotationIdentity:
		r = local
	case dxgiRotation90:
		r = image.Rect(local.Min.Y, texture.Y-local.Max.X, local.Max.Y, texture.Y-local.Min.X)
	case dxgiRotation180:
		r = image.Rect(texture.X-local.Max.X, texture.Y-local.Max.Y, texture.X-local.Min.X, texture.Y-local.Min.Y)
	case dxgiRotation270:
		r = image.Rect(texture.X-local.Max.Y, local.Min.X, texture.X-local.Min.Y, local.Max.X)
	default:
		return image.Rectangle{}, false
	}
	return r, !r.Empty() && r.In(image.Rectangle{Max: texture})
}

// normalizeDXGIFrame rotates pixels of the unrotated Desktop Duplication
// surface into desktop orientation. The caller already copied GPU memory into
// a private RGBA buffer, so this helper never touches a live native resource.
func normalizeDXGIFrame(src *image.RGBA, rotation uint32) (*image.RGBA, error) {
	if src == nil || src.Bounds().Empty() {
		return nil, fmt.Errorf("%w: empty DXGI frame", ErrUnavailable)
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	size := image.Rect(0, 0, w, h)
	switch rotation {
	case dxgiRotationUnspecified, dxgiRotationIdentity:
		return src, nil
	case dxgiRotation90, dxgiRotation270:
		size = image.Rect(0, 0, h, w)
	case dxgiRotation180:
	default:
		return nil, fmt.Errorf("%w: unsupported DXGI rotation %d", ErrUnavailable, rotation)
	}
	out := image.NewRGBA(size)
	for y := 0; y < h; y++ {
		row := src.Pix[y*src.Stride:][:w*4]
		// First destination byte of this source row and the step per pixel.
		var at, step int
		switch rotation {
		case dxgiRotation90: // column h-1-y, downwards
			at, step = (h-1-y)*4, out.Stride
		case dxgiRotation180: // row h-1-y, right to left
			at, step = (h-1-y)*out.Stride+(w-1)*4, -4
		case dxgiRotation270: // column y, upwards
			at, step = (w-1)*out.Stride+y*4, -out.Stride
		}
		for x := 0; x < len(row); x += 4 {
			binary.LittleEndian.PutUint32(out.Pix[at:at+4], binary.LittleEndian.Uint32(row[x:x+4]))
			at += step
		}
	}
	return out, nil
}
