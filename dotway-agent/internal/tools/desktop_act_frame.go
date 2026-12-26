package tools

import (
	"image"
	"math"
	"runtime"
	"sync"
)

// The picture handling of desktop.act (Spec 014) follows OpenSky
// (https://github.com/saadkamal/opensky, MIT, see third_party/OpenSky-LICENSE):
// the longest side is at most 1440 px, JPEG quality is 78 for the display and
// 92 for a close-up, and pictures are compared with the same tolerances.
const (
	actMaxEdge       = 1440
	actQuality       = 78
	actDetailQuality = 92
	actPatchWidth    = 240
	actPatchHeight   = 108
	actPixelDistance = 84 // |dR|+|dG|+|dB| above this is a different pixel
	actPatchLimit    = 320
	actAreaEdge      = 4
	actAreaFew       = 78
)

// actArea is a rectangle in thousandths of the picture.
type actArea struct{ X, Y, W, H float64 }

var actEverything = actArea{0, 0, 1000, 1000}

// actScale shrinks a frame so that its longest side is at most maxEdge. It
// always returns pixels the caller owns, because frames are kept for later
// comparison while native buffers may be reused.
func actScale(src image.Image, maxEdge int) *image.RGBA {
	in := toRGBA(src)
	w, h := in.Rect.Dx(), in.Rect.Dy()
	dw, dh := targetSize(w, h, maxEdge)
	if dw == w && dh == h {
		out := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := range h {
			copy(out.Pix[y*out.Stride:(y+1)*out.Stride], in.Pix[y*in.Stride:y*in.Stride+w*4])
		}
		return out
	}
	return actShrink(in, dw, dh)
}

// actTap is one source column or row with its share of a destination pixel.
// The shares of one destination pixel add up to 1<<12.
type actTap struct {
	index  int32
	weight uint32
}

type actTaps struct {
	start []int32 // start[d] to start[d+1] index into taps
	taps  []actTap
}

func newActTaps(src, dst int) actTaps {
	scale := float64(src) / float64(dst)
	t := actTaps{start: make([]int32, dst+1), taps: make([]actTap, 0, dst*(int(scale)+2))}
	for d := range dst {
		from, to := float64(d)*scale, float64(d+1)*scale
		first, left := len(t.taps), uint32(1<<12)
		for s := int(from); s < src && float64(s) < to; s++ {
			share := math.Min(to, float64(s+1)) - math.Max(from, float64(s))
			weight := min(uint32(share/scale*(1<<12)+0.5), left)
			if weight == 0 {
				continue
			}
			left -= weight
			t.taps = append(t.taps, actTap{int32(s), weight})
		}
		t.taps[first].weight += left // rounding remainder
		t.start[d+1] = int32(len(t.taps))
	}
	return t
}

// actShrink is an exact area average in fixed point, split over a few
// goroutines. It exists because the watch after each step scales every sample.
func actShrink(in *image.RGBA, dw, dh int) *image.RGBA {
	columns, rows := newActTaps(in.Rect.Dx(), dw), newActTaps(in.Rect.Dy(), dh)
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	workers := max(1, min(4, runtime.GOMAXPROCS(0)))
	var wait sync.WaitGroup
	for n := range workers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			line, sum := make([]uint32, dw*3), make([]uint32, dw*3)
			last := int32(-1)
			for y := n * dh / workers; y < (n+1)*dh/workers; y++ {
				clear(sum)
				for _, tap := range rows.taps[rows.start[y]:rows.start[y+1]] {
					if tap.index != last {
						actShrinkRow(line, in.Pix[int(tap.index)*in.Stride:], columns)
						last = tap.index
					}
					for i, v := range line {
						sum[i] += v * tap.weight
					}
				}
				dst := out.Pix[y*out.Stride : y*out.Stride+dw*4]
				for x := range dw {
					dst[x*4] = uint8((sum[x*3] + 1<<19) >> 20)
					dst[x*4+1] = uint8((sum[x*3+1] + 1<<19) >> 20)
					dst[x*4+2] = uint8((sum[x*3+2] + 1<<19) >> 20)
					dst[x*4+3] = 255
				}
			}
		}()
	}
	wait.Wait()
	return out
}

// actShrinkRow keeps 8 fractional bits, so a row times its weight fits 32 bits.
func actShrinkRow(line []uint32, row []uint8, columns actTaps) {
	for x := range len(columns.start) - 1 {
		var r, g, b uint32
		for _, tap := range columns.taps[columns.start[x]:columns.start[x+1]] {
			p := row[int(tap.index)*4 : int(tap.index)*4+3]
			r += uint32(p[0]) * tap.weight
			g += uint32(p[1]) * tap.weight
			b += uint32(p[2]) * tap.weight
		}
		line[x*3], line[x*3+1], line[x*3+2] = (r+8)>>4, (g+8)>>4, (b+8)>>4
	}
}

// actDetailRect keeps both edges inside the requested area and returns what
// was really cut out, in thousandths.
func actDetailRect(width, height int, box actArea) (image.Rectangle, actArea, bool) {
	left := int(math.Ceil(float64(width) * box.X / 1000))
	top := int(math.Ceil(float64(height) * box.Y / 1000))
	right := int(math.Floor(float64(width) * (box.X + box.W) / 1000))
	bottom := int(math.Floor(float64(height) * (box.Y + box.H) / 1000))
	r := image.Rect(left, top, right, bottom)
	if right <= left || bottom <= top || !r.In(image.Rect(0, 0, width, height)) {
		return image.Rectangle{}, actArea{}, false
	}
	return r, actArea{
		float64(left) * 1000 / float64(width), float64(top) * 1000 / float64(height),
		float64(r.Dx()) * 1000 / float64(width), float64(r.Dy()) * 1000 / float64(height),
	}, true
}

// actPatch is the area around a point that must stay the same before a click.
func actPatch(size image.Point, x, y float64) image.Rectangle {
	at := func(middle float64, length, most int) int {
		return min(most-length, max(0, int(math.Round(middle-float64(length)/2))))
	}
	w, h := min(actPatchWidth, size.X), min(actPatchHeight, size.Y)
	left, top := at(x*float64(size.X)/1000, w, size.X), at(y*float64(size.Y)/1000, h, size.Y)
	return image.Rect(left, top, left+w, top+h)
}

func actAreaRect(size image.Point, area actArea) image.Rectangle {
	return image.Rect(
		int(math.Floor(area.X*float64(size.X)/1000))-actAreaEdge,
		int(math.Floor(area.Y*float64(size.Y)/1000))-actAreaEdge,
		int(math.Ceil((area.X+area.W)*float64(size.X)/1000))+actAreaEdge,
		int(math.Ceil((area.Y+area.H)*float64(size.Y)/1000))+actAreaEdge,
	).Intersect(image.Rectangle{Max: size})
}

// actSame ignores small fluctuations and a blinking caret, not a new button.
// few raises the allowance for a small area that receives keys.
func actSame(a, b *image.RGBA, rect image.Rectangle, few int) bool {
	if a == nil || b == nil || a.Rect != b.Rect {
		return false
	}
	if a == b {
		return true
	}
	rect = rect.Intersect(a.Rect)
	if rect.Empty() {
		return false
	}
	limit := min(actPatchLimit, max(few, int(math.Ceil(float64(rect.Dx()*rect.Dy())*0.003))))
	different := 0
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		from, to := y*a.Stride+rect.Min.X*4, y*a.Stride+rect.Max.X*4
		p, q := a.Pix[from:to], b.Pix[from:to]
		for i := 0; i+3 < len(p); i += 4 {
			if p[i] == q[i] && p[i+1] == q[i+1] && p[i+2] == q[i+2] {
				continue
			}
			if actApart(p[i:i+3], q[i:i+3]) > actPixelDistance {
				if different++; different > limit {
					return false
				}
			}
		}
	}
	return true
}

func actApart(p, q []uint8) int {
	return desktopAbsInt(int(p[0])-int(q[0])) + desktopAbsInt(int(p[1])-int(q[1])) + desktopAbsInt(int(p[2])-int(q[2]))
}

func (a actArea) clip() actArea {
	x, y := max(a.X, 0), max(a.Y, 0)
	return actArea{x, y, min(a.X+a.W, 1000) - x, min(a.Y+a.H, 1000) - y}
}

func (a actArea) empty() bool { return a.W <= 0 || a.H <= 0 }
