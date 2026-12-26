package tools

import (
	"bytes"
	"image"
	"sync"
)

// Spec012 FR-012-011. Buffers that held screen pixels are zeroed before they
// enter a pool, so everything in a pool is zero and nothing from one capture
// can surface in another, even after Local Stop.
//
// image/png's EncoderBuffer is not pooled: it keeps the last rows it encoded
// and offers no way to clear them.

// maxPooledPixels keeps an unusual multi-monitor frame from staying resident.
const maxPooledPixels = 64 << 20

var pixelBuffers, encodeBuffers sync.Pool

func acquirePixels(size int) []byte {
	if held, ok := pixelBuffers.Get().(*[]byte); ok && cap(*held) >= size {
		return (*held)[:size]
	}
	return make([]byte, size)
}

func releasePixels(pix []byte) {
	if cap(pix) == 0 || cap(pix) > maxPooledPixels {
		return
	}
	clear(pix)
	pixelBuffers.Put(&pix)
}

// newPooledRGBA returns a zeroed image, like image.NewRGBA.
func newPooledRGBA(width, height int) *image.RGBA {
	return &image.RGBA{Pix: acquirePixels(width * height * 4), Stride: width * 4, Rect: image.Rect(0, 0, width, height)}
}

// releaseRGBA hands an image back once nothing reads it any more. The image is
// emptied, so a late reader fails instead of seeing another capture. Never
// release an image that a retained frame or a running encoder still uses.
func releaseRGBA(img *image.RGBA) {
	if img == nil {
		return
	}
	pix := img.Pix
	img.Pix, img.Stride, img.Rect = nil, 0, image.Rectangle{}
	releasePixels(pix)
}

func acquireEncodeBuffer() *bytes.Buffer {
	if held, ok := encodeBuffers.Get().(*bytes.Buffer); ok {
		return held
	}
	return new(bytes.Buffer)
}

// releaseEncodeBuffer clears the encoded screenshot too. Callers must have
// copied what they return.
func releaseEncodeBuffer(buf *bytes.Buffer) {
	if buf.Cap() > maxPooledPixels {
		return
	}
	held := buf.Bytes()
	clear(held[:cap(held)])
	buf.Reset()
	encodeBuffers.Put(buf)
}

// resizeScratches holds the per-worker rows of the generic area average.
var resizeScratches sync.Pool

func acquireResizeScratch(size int) *[]float32 {
	if held, ok := resizeScratches.Get().(*[]float32); ok && cap(*held) >= size {
		*held = (*held)[:size]
		return held
	}
	rows := make([]float32, size)
	return &rows
}

func releaseResizeScratch(rows *[]float32) {
	clear(*rows)
	resizeScratches.Put(rows)
}
