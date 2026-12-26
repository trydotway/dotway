package tools

import (
	"encoding/binary"
	"image"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
)

// Exact area averaging for screenshots (Spec009 W12, Spec012 FR-012-010).
// Every path returns the same average. 2:1, 3:1 and 3:2 are the common display
// sizes scaled to the 1280 px profile and avoid floating point; other ratios
// use the generic path.

const (
	// Rows are split across a few goroutines only for frames that would
	// otherwise take several milliseconds.
	parallelResizePixels = 1 << 20
	maxResizeWorkers     = 4
)

// resizeArea downscales with exact area averaging, which keeps thin text strokes
// legible instead of dropping or ANDing pixels.
func resizeArea(src image.Image, dw, dh int) *image.RGBA {
	in := toRGBA(src)
	sw, sh := in.Rect.Dx(), in.Rect.Dy()
	if dw >= sw && dh >= sh {
		return in
	}
	if dw > 0 && dh > 0 {
		if sw%dw == 0 && sh%dh == 0 {
			return resizeAreaInteger(in, dw, dh, sw/dw, sh/dh)
		}
		if sw*2 == dw*3 && sh*2 == dh*3 && dw%2 == 0 && dh%2 == 0 {
			return resizeArea3to2(in, dw, dh)
		}
	}
	return resizeAreaGeneric(in, dw, dh)
}

// resizeRows calls fn for consecutive row ranges that start at a multiple of
// step. Ranges never overlap, so the result does not depend on the split.
func resizeRows(rows, step, sourcePixels int, fn func(from, to int)) {
	workers := min(runtime.GOMAXPROCS(0), maxResizeWorkers, rows/step)
	if sourcePixels < parallelResizePixels || workers < 2 {
		fn(0, rows)
		return
	}
	// One closure serves every worker; it takes its range from the counter.
	var state struct {
		wg   sync.WaitGroup
		next atomic.Int32
	}
	units := rows / step
	work := func() {
		defer state.wg.Done()
		i := int(state.next.Add(1))
		from, to := units*(i-1)/workers*step, units*i/workers*step
		if i == workers {
			to = rows
		}
		fn(from, to)
	}
	state.wg.Add(workers)
	for range workers - 1 {
		go work()
	}
	work()
	state.wg.Wait()
}

// A pixel is split into two words with 16-bit lanes, red with blue and green
// with alpha, so up to 257 samples can be summed without a carry.
const laneMask = 0x00FF00FF

func pixelLanes(p []byte) (rb, ga uint32) {
	v := binary.LittleEndian.Uint32(p)
	return v & laneMask, v >> 8 & laneMask
}

// resizeAreaInteger is the exact box filter for integer scale ratios such as
// 2560x1440 to 1280x720. It is mathematically the same area average as
// resizeAreaGeneric but avoids taps and float accumulation.
func resizeAreaInteger(in *image.RGBA, dw, dh, scaleX, scaleY int) *image.RGBA {
	out := newPooledRGBA(dw, dh)
	pixels := in.Rect.Dx() * in.Rect.Dy()
	switch {
	case scaleX == 2 && scaleY == 2:
		resizeRows(dh, 1, pixels, func(from, to int) { resizeRows2x(in, out, from, to) })
	case scaleX == 3 && scaleY == 3:
		resizeRows(dh, 1, pixels, func(from, to int) { resizeRows3x(in, out, from, to) })
	default:
		resizeRows(dh, 1, pixels, func(from, to int) { resizeRowsBox(in, out, scaleX, scaleY, from, to) })
	}
	return out
}

func resizeRows2x(in, out *image.RGBA, from, to int) {
	width := out.Rect.Dx()
	const round = 2<<16 | 2
	for y := from; y < to; y++ {
		row0 := in.Pix[y*2*in.Stride:][:width*8]
		row1 := in.Pix[(y*2+1)*in.Stride:][:width*8]
		dst := out.Pix[y*out.Stride:][:width*4]
		for len(dst) >= 4 && len(row0) >= 8 && len(row1) >= 8 {
			rb0, ga0 := pixelLanes(row0)
			rb1, ga1 := pixelLanes(row0[4:])
			rb2, ga2 := pixelLanes(row1)
			rb3, ga3 := pixelLanes(row1[4:])
			rb := (rb0 + rb1 + rb2 + rb3 + round) >> 2 & laneMask
			g := (ga0 + ga1 + ga2 + ga3 + round) >> 2 & 0xFF
			binary.LittleEndian.PutUint32(dst, rb|g<<8|0xFF000000)
			dst, row0, row1 = dst[4:], row0[8:], row1[8:]
		}
	}
}

func resizeRows3x(in, out *image.RGBA, from, to int) {
	width := out.Rect.Dx()
	for y := from; y < to; y++ {
		row0 := in.Pix[y*3*in.Stride:][:width*12]
		row1 := in.Pix[(y*3+1)*in.Stride:][:width*12]
		row2 := in.Pix[(y*3+2)*in.Stride:][:width*12]
		dst := out.Pix[y*out.Stride:][:width*4]
		for len(dst) >= 4 && len(row0) >= 12 && len(row1) >= 12 && len(row2) >= 12 {
			rb0, ga0 := pixelLanes(row0)
			rb1, ga1 := pixelLanes(row0[4:])
			rb2, ga2 := pixelLanes(row0[8:])
			rb3, ga3 := pixelLanes(row1)
			rb4, ga4 := pixelLanes(row1[4:])
			rb5, ga5 := pixelLanes(row1[8:])
			rb6, ga6 := pixelLanes(row2)
			rb7, ga7 := pixelLanes(row2[4:])
			rb8, ga8 := pixelLanes(row2[8:])
			putNinth(dst, rb0+rb1+rb2+rb3+rb4+rb5+rb6+rb7+rb8, ga0+ga1+ga2+ga3+ga4+ga5+ga6+ga7+ga8)
			dst, row0, row1, row2 = dst[4:], row0[12:], row1[12:], row2[12:]
		}
	}
}

// putNinth writes lane sums of total weight nine.
func putNinth(dst []byte, rb, ga uint32) {
	r, g, b := (rb&0xFFFF+4)/9, (ga&0xFFFF+4)/9, (rb>>16+4)/9
	binary.LittleEndian.PutUint32(dst, r|g<<8|b<<16|0xFF000000)
}

func resizeRowsBox(in, out *image.RGBA, scaleX, scaleY, from, to int) {
	width := out.Rect.Dx()
	denom := uint32(scaleX * scaleY)
	round := denom / 2
	for y := from; y < to; y++ {
		for x := range width {
			var r, g, b uint32
			for sy := range scaleY {
				row := in.Pix[(y*scaleY+sy)*in.Stride+x*scaleX*4:][:scaleX*4]
				for ; len(row) >= 4; row = row[4:] {
					r += uint32(row[0])
					g += uint32(row[1])
					b += uint32(row[2])
				}
			}
			i := y*out.Stride + x*4
			out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] =
				uint8((r+round)/denom), uint8((g+round)/denom), uint8((b+round)/denom), 255
		}
	}
}

// resizeArea3to2 maps every 3x3 source block to 2x2 pixels, for example
// 1920x1080 to 1280x720. Each output pixel covers one whole source pixel, half
// of two neighbours and a quarter of the diagonal one: weights 4, 2, 2, 1 of 9.
func resizeArea3to2(in *image.RGBA, dw, dh int) *image.RGBA {
	out := newPooledRGBA(dw, dh)
	resizeRows(dh, 2, in.Rect.Dx()*in.Rect.Dy(), func(from, to int) {
		for y := from; y < to; y += 2 {
			top := in.Pix[y/2*3*in.Stride:][:dw*6]
			middle := in.Pix[(y/2*3+1)*in.Stride:][:dw*6]
			bottom := in.Pix[(y/2*3+2)*in.Stride:][:dw*6]
			resizeRow3to2(out.Pix[y*out.Stride:][:dw*4], top, middle)
			resizeRow3to2(out.Pix[(y+1)*out.Stride:][:dw*4], bottom, middle)
		}
	})
	return out
}

// resizeRow3to2 averages one output row from its whole and its half row.
func resizeRow3to2(dst, whole, half []byte) {
	for len(dst) >= 8 && len(whole) >= 12 && len(half) >= 12 {
		wrb0, wga0 := pixelLanes(whole)
		wrb1, wga1 := pixelLanes(whole[4:])
		wrb2, wga2 := pixelLanes(whole[8:])
		hrb0, hga0 := pixelLanes(half)
		hrb1, hga1 := pixelLanes(half[4:])
		hrb2, hga2 := pixelLanes(half[8:])
		putNinth(dst, 4*wrb0+2*(wrb1+hrb0)+hrb1, 4*wga0+2*(wga1+hga0)+hga1)
		putNinth(dst[4:], 4*wrb2+2*(wrb1+hrb2)+hrb1, 4*wga2+2*(wga1+hga2)+hga1)
		dst, whole, half = dst[8:], whole[12:], half[12:]
	}
}

// axisTaps lists, for each destination sample, the consecutive source samples
// it covers and their coverage weights (summing to 1). It is flat so that a
// resize allocates a handful of slices instead of one per output row and column.
type axisTaps struct {
	first, end []int // source start, and end offset into weight
	weight     []float32
}

// areaTapsXY builds both axes in shared backing arrays.
func areaTapsXY(sw, dw, sh, dh int) (x, y axisTaps) {
	index := make([]int, 2*(dw+dh))
	weight := make([]float32, sw+2*dw+sh+2*dh)
	x = areaTaps(sw, dw, index[:2*dw], weight[:0:sw+2*dw])
	return x, areaTaps(sh, dh, index[2*dw:], weight[sw+2*dw:][:0])
}

func areaTaps(src, dst int, index []int, weight []float32) axisTaps {
	taps := axisTaps{first: index[:dst], end: index[dst:], weight: weight}
	scale := float64(src) / float64(dst)
	for d := range dst {
		start, end := float64(d)*scale, float64(d+1)*scale
		taps.first[d] = int(start)
		for s := int(start); s < src && float64(s) < end; s++ {
			lo, hi := math.Max(start, float64(s)), math.Min(end, float64(s+1))
			if hi > lo {
				taps.weight = append(taps.weight, float32((hi-lo)/scale))
			} else if len(taps.weight) == taps.offset(d) {
				taps.first[d]++ // rounding put the start on a pixel edge
			}
		}
		taps.end[d] = len(taps.weight)
	}
	return taps
}

func (t axisTaps) offset(d int) int {
	if d == 0 {
		return 0
	}
	return t.end[d-1]
}

func (t axisTaps) at(d int) (first int, weight []float32) {
	return t.first[d], t.weight[t.offset(d):t.end[d]]
}

func resizeAreaGeneric(in *image.RGBA, dw, dh int) *image.RGBA {
	sw, sh := in.Rect.Dx(), in.Rect.Dy()
	xTaps, yTaps := areaTapsXY(sw, dw, sh, dh)
	out := newPooledRGBA(dw, dh)
	resizeRows(dh, 1, sw*sh, func(from, to int) { resizeRowsGeneric(in, out, xTaps, yTaps, from, to) })
	return out
}

func resizeRowsGeneric(in, out *image.RGBA, xTaps, yTaps axisTaps, from, to int) {
	dw := out.Rect.Dx()
	// A destination row only needs the source rows covered by its taps.
	// Keep the most recent horizontal row for neighboring fractional taps.
	scratch := acquireResizeScratch(dw * 6)
	defer releaseResizeScratch(scratch)
	horizontal, accum := (*scratch)[:dw*3], (*scratch)[dw*3:]
	lastRow := -1
	for y := from; y < to; y++ {
		clear(accum)
		firstRow, rowWeights := yTaps.at(y)
		for i, rowWeight := range rowWeights {
			if source := firstRow + i; source != lastRow {
				row := in.Pix[source*in.Stride:]
				for x := range dw {
					first, weights := xTaps.at(x)
					cells := row[first*4:][:len(weights)*4]
					var r, g, b float32
					for _, weight := range weights {
						r += float32(cells[0]) * weight
						g += float32(cells[1]) * weight
						b += float32(cells[2]) * weight
						cells = cells[4:]
					}
					horizontal[x*3], horizontal[x*3+1], horizontal[x*3+2] = r, g, b
				}
				lastRow = source
			}
			for i, sample := range horizontal {
				accum[i] += sample * rowWeight
			}
		}
		for x := range dw {
			i := y*out.Stride + x*4
			out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] =
				clampByte(accum[x*3]), clampByte(accum[x*3+1]), clampByte(accum[x*3+2]), 255
		}
	}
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
