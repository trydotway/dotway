package tools

import (
	"bytes"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
)

// coordinateSpace maps image pixels of one frame to screen pixels.
type coordinateSpace struct {
	OriginX, OriginY          int
	ScaleX, ScaleY            float64
	ImageWidth, ImageHeight   int
	ScreenWidth, ScreenHeight int
	StateEpoch                uint64
}

func newCoordinateSpace(rect image.Rectangle, imageWidth, imageHeight int, epoch uint64) *coordinateSpace {
	if imageWidth <= 0 || imageHeight <= 0 || rect.Empty() {
		return nil
	}
	return &coordinateSpace{
		OriginX: rect.Min.X, OriginY: rect.Min.Y,
		ScaleX: float64(rect.Dx()) / float64(imageWidth), ScaleY: float64(rect.Dy()) / float64(imageHeight),
		ImageWidth: imageWidth, ImageHeight: imageHeight,
		ScreenWidth: rect.Dx(), ScreenHeight: rect.Dy(), StateEpoch: epoch,
	}
}

func (c *coordinateSpace) toScreen(p image.Point) (image.Point, bool) {
	if p.X < 0 || p.Y < 0 || p.X >= c.ImageWidth || p.Y >= c.ImageHeight {
		return image.Point{}, false
	}
	x := min(c.ScreenWidth-1, int(math.Round(float64(p.X)*c.ScaleX)))
	y := min(c.ScreenHeight-1, int(math.Round(float64(p.Y)*c.ScaleY)))
	return image.Pt(c.OriginX+x, c.OriginY+y), true
}

func (c *coordinateSpace) toMap() map[string]any {
	return map[string]any{
		"origin_x": c.OriginX, "origin_y": c.OriginY,
		"scale_x": math.Round(c.ScaleX*1e6) / 1e6, "scale_y": math.Round(c.ScaleY*1e6) / 1e6,
		"image_width": c.ImageWidth, "image_height": c.ImageHeight,
		"screen_width": c.ScreenWidth, "screen_height": c.ScreenHeight,
		"state_epoch": c.StateEpoch,
	}
}

// targetSize keeps the aspect ratio and limits the longest edge; it never upscales.
func targetSize(w, h, maxEdge int) (int, int) {
	if maxEdge <= 0 || (w <= maxEdge && h <= maxEdge) {
		return w, h
	}
	if w >= h {
		return maxEdge, max(1, int(math.Round(float64(h)*float64(maxEdge)/float64(w))))
	}
	return max(1, int(math.Round(float64(w)*float64(maxEdge)/float64(h)))), maxEdge
}

func toRGBA(src image.Image) *image.RGBA {
	if rgba, ok := src.(*image.RGBA); ok && rgba.Rect.Min == (image.Point{}) {
		return rgba
	}
	b := src.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Rect, src, b.Min, draw.Src)
	return out
}

type areaTap struct {
	index  int
	weight float32
}

// areaTaps returns, for each destination sample, the source samples it covers
// and their coverage weights (summing to 1).
func areaTaps(src, dst int) [][]areaTap {
	taps := make([][]areaTap, dst)
	scale := float64(src) / float64(dst)
	for d := 0; d < dst; d++ {
		start, end := float64(d)*scale, float64(d+1)*scale
		for s := int(start); s < src && float64(s) < end; s++ {
			lo, hi := math.Max(start, float64(s)), math.Min(end, float64(s+1))
			if hi > lo {
				taps[d] = append(taps[d], areaTap{s, float32((hi - lo) / scale)})
			}
		}
	}
	return taps
}

// resizeArea downscales with exact area averaging, which keeps thin text strokes
// legible instead of dropping or ANDing pixels.
func resizeArea(src image.Image, dw, dh int) *image.RGBA {
	in := toRGBA(src)
	sw, sh := in.Rect.Dx(), in.Rect.Dy()
	if dw >= sw && dh >= sh {
		return in
	}
	xTaps, yTaps := areaTaps(sw, dw), areaTaps(sh, dh)
	// A destination row only needs the source rows covered by its taps.
	// Keep the most recent horizontal row for neighboring fractional taps.
	horizontal := make([]float32, dw*3)
	accum := make([]float32, dw*3)
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	lastRow := -1
	for y, taps := range yTaps {
		clear(accum)
		for _, t := range taps {
			if t.index != lastRow {
				row := in.Pix[t.index*in.Stride:]
				for x, xtaps := range xTaps {
					var r, g, b float32
					for _, xtap := range xtaps {
						p := row[xtap.index*4:]
						r += float32(p[0]) * xtap.weight
						g += float32(p[1]) * xtap.weight
						b += float32(p[2]) * xtap.weight
					}
					horizontal[x*3], horizontal[x*3+1], horizontal[x*3+2] = r, g, b
				}
				lastRow = t.index
			}
			for i, sample := range horizontal {
				accum[i] += sample * t.weight
			}
		}
		for x := range dw {
			i := y*out.Stride + x*4
			out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] =
				clampByte(accum[x*3]), clampByte(accum[x*3+1]), clampByte(accum[x*3+2]), 255
		}
	}
	return out
}

func clampByte(v float32) uint8 {
	switch {
	case v <= 0:
		return 0
	case v >= 255:
		return 255
	default:
		return uint8(v + 0.5)
	}
}

// encodeDesktopImage returns encoded bytes and MIME type.
func encodeDesktopImage(img image.Image, format string, quality int) ([]byte, string, error) {
	var buf bytes.Buffer
	if format == "png" {
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/png", nil
	}
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), "image/jpeg", nil
}

const thumbWidth, thumbHeight = 32, 18

type thumbGrid [thumbWidth * thumbHeight]byte

// sampleThumb uses quantized luminance averages so tiny changes such as a
// blinking caret rarely affect settlement.
func sampleThumb(img image.Image) thumbGrid {
	in := toRGBA(img)
	w, h := in.Rect.Dx(), in.Rect.Dy()
	var cells thumbGrid
	for gy := range thumbHeight {
		y0, y1 := gy*h/thumbHeight, max((gy+1)*h/thumbHeight, gy*h/thumbHeight+1)
		for gx := range thumbWidth {
			x0, x1 := gx*w/thumbWidth, max((gx+1)*w/thumbWidth, gx*w/thumbWidth+1)
			var sum, n uint64
			stepX, stepY := max(1, (x1-x0)/8), max(1, (y1-y0)/8)
			for y := y0; y < y1 && y < h; y += stepY {
				row := in.Pix[y*in.Stride:]
				for x := x0; x < x1 && x < w; x += stepX {
					p := row[x*4:]
					sum += uint64(p[0])*299 + uint64(p[1])*587 + uint64(p[2])*114
					n++
				}
			}
			if n > 0 {
				cells[gy*thumbWidth+gx] = byte(sum/n/1000) >> 3
			}
		}
	}
	return cells
}
