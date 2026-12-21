package computer

import (
	"bytes"
	_ "embed"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"sync"
	"time"

	xd "golang.org/x/image/draw"
)

// Only presentation survives across successful calls. This is not a grant TTL.
const IndicatorStandby = 30 * time.Second
const winkTime = 120 * time.Millisecond
const writeTime = 480 * time.Millisecond
const openingTime = winkTime + writeTime
const quietFade = 360 * time.Millisecond

//go:embed brand/dotway-logo.png
var goldenControlLogoPNG []byte

// Fixed Vietnamese label masks at 4x. No remote text, titles or task content.
//
//go:embed brand/status-vi.png
var statusStrip []byte

var badgeAssets = sync.OnceValues(func() ([2]image.Image, error) {
	var images [2]image.Image
	for i, raw := range [][]byte{goldenControlLogoPNG, statusStrip} {
		im, e := png.Decode(bytes.NewReader(raw))
		if e != nil {
			return images, e
		}
		images[i] = im
	}
	if images[0].Bounds() != image.Rect(0, 0, 647, 417) || images[1].Bounds() != image.Rect(0, 0, 560, 384) {
		return images, ErrUnavailable
	}
	return images, nil
})

func goldenScale(n, dpi int) int { return max(1, (n*dpi+48)/96) }

type goldenLayout struct{ monitor, chip, stop image.Rectangle }

func goldenLayoutFor(m image.Rectangle, dpi int) (goldenLayout, bool) {
	px := func(n int) int { return goldenScale(n, dpi) }
	w, h := px(188), px(84)
	x, y := m.Min.X+(m.Dx()-w)/2, m.Min.Y+px(18)
	g := goldenLayout{m, image.Rect(x, y, x+w, y+h), image.Rect(px(148), px(40), px(188), px(80))}
	return g, dpi >= 72 && dpi <= 768 && g.chip.In(m) && g.stop.Add(g.chip.Min).In(g.chip)
}
func (g goldenLayout) clamp(p image.Point) image.Point {
	return image.Pt(max(g.monitor.Min.X, min(p.X, g.monitor.Max.X-g.chip.Dx())), max(g.monitor.Min.Y, min(p.Y, g.monitor.Max.Y-g.chip.Dy())))
}
func (g goldenLayout) contains(p image.Point) bool {
	w, h := g.chip.Dx(), g.chip.Dy()
	return p.In(image.Rect(0, 0, w, h)) && (p.Y >= h*40/84 || p.X >= w*59/188 && p.X < w*129/188)
}
func goldenStatus(mode ControlMode, stopped bool) string {
	if stopped {
		return "Đã dừng"
	}
	switch mode {
	case ControlControlling:
		return "Đang điều khiển"
	case ControlStandby:
		return "Đang chờ"
	default:
		return "Đang quan sát"
	}
}
func badgeIndex(m ControlMode, stopped bool) int {
	if stopped {
		return 3
	}
	if m == ControlControlling {
		return 0
	}
	if m == ControlStandby {
		return 2
	}
	return 1
}
func unit(t float64) float64       { return max(0, min(t, 1)) }
func smoothUnit(t float64) float64 { p := unit(t); return p * p * (3 - 2*p) }
func badgeMotion(age time.Duration, reduced bool) (blink, ink float64) {
	if reduced || age >= openingTime {
		return 0, 1
	}
	if age < winkTime {
		v := math.Sin(math.Pi * unit(float64(age)/float64(winkTime)))
		return v * v, 0
	}
	t := unit(float64(age-winkTime) / float64(writeTime))
	return 0, t - .32*math.Sin(2*math.Pi*t)/(2*math.Pi)
}

// Centre-line of the approved V2 pen, in source PNG coordinates.
// The pen changes visibility only. Colour, silhouette and folds are original.
type penSample struct{ x, y, r float64 }

var badgeRoute = func() []penSample {
	var pts []penSample
	start := [2]float64{61, 237}
	var length float64
	for _, b := range [][6]float64{{96, 257, 129, 344, 154, 344}, {195, 344, 279, 165, 325, 165}, {359, 165, 386, 343, 415, 343}, {444, 343, 538, 141, 578, 66}} {
		last := start
		for j := 1; j <= 60; j++ {
			t := float64(j) / 60
			u := 1 - t
			v := func(k int) float64 { return u*u*u*start[k] + 3*u*u*t*b[k] + 3*u*t*t*b[k+2] + t*t*t*b[k+4] }
			x, y := v(0), v(1)
			length += math.Hypot(x-last[0], y-last[1])
			pts = append(pts, penSample{x, y, length})
			last = [2]float64{x, y}
		}
		start = last
	}
	return pts
}()

type stopVisual uint8

const (
	stopNormal stopVisual = iota
	stopHover
	stopPressed
)

type badgePainter struct {
	dpi                   int
	base, body, dot, work *image.RGBA
	text                  [4]*image.RGBA
	reveal                []uint16
}

func scalePiece(im image.Image, src image.Rectangle, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xd.CatmullRom.Scale(dst, dst.Bounds(), im, src, draw.Src, nil)
	return dst
}
func newBadge(dpi int) (*badgePainter, error) {
	assets, err := badgeAssets()
	if err != nil {
		return nil, err
	}
	px := func(n int) int { return goldenScale(n, dpi) }
	b := &badgePainter{dpi: dpi}
	b.base = image.NewRGBA(image.Rect(0, 0, px(188), px(84)))
	b.work = image.NewRGBA(b.base.Rect)
	b.body = scalePiece(assets[0], assets[0].Bounds(), px(68), px(44))
	b.dot = scalePiece(assets[0], image.Rect(47, 0, 219, 171), px(18), px(18))
	for i := range b.text {
		b.text[i] = scalePiece(assets[1], image.Rect(0, i*96, 560, (i+1)*96), px(140), px(24))
	}
	b.reveal = make([]uint16, b.body.Rect.Dx()*b.body.Rect.Dy())
	total := badgeRoute[len(badgeRoute)-1].r + 67
	for y := 0; y < b.body.Rect.Dy(); y++ {
		for x := 0; x < b.body.Rect.Dx(); x++ {
			i := y*b.body.Rect.Dx() + x
			xx, yy := (float64(x)+.5)*647/float64(b.body.Rect.Dx()), (float64(y)+.5)*417/float64(b.body.Rect.Dy())
			if xx < 221 && yy < 172 {
				b.body.SetRGBA(x, y, color.RGBA{})
				continue
			}
			if b.body.Pix[4*i+3] == 0 {
				continue
			}
			at := math.Hypot(xx-61, yy-237)
			if at > 67 {
				at = total
				for _, p := range badgeRoute {
					dx, dy := xx-p.x, yy-p.y
					radius := 67 + 16*smoothUnit(p.r/87)
					if dx*dx+dy*dy <= radius*radius {
						at = p.r + 67
						break
					}
				}
			}
			b.reveal[i] = uint16(65535 * unit(at/total))
		}
	}
	// The surface itself is translucent. Never sample or cache desktop pixels.
	s := float64(dpi) / 96
	for y := 0; y < b.base.Rect.Dy(); y++ {
		for x := 0; x < b.base.Rect.Dx(); x++ {
			fx, fy := (float64(x)+.5)/s, (float64(y)+.5)/s
			d := 20 - math.Hypot(max(0, math.Abs(fx-94)-74), fy-60)
			if d < -.5/s {
				continue
			}
			rim := unit(1.35 - d*s)
			lit := .58*math.Exp(-math.Abs(fy-40)/5) + .23*math.Exp(-math.Abs(fy-80)/3) + .09*math.Cos(fx/26)
			v := unit(lit + .64*rim)
			c := color.NRGBA{byte(35 + 170*v), byte(55 + 170*v), byte(104 + 143*v), byte((202 + 31*rim) * unit(.5+d*s))}
			sd := 13.2 - math.Hypot(fx-168, fy-60)
			if sd > 0 {
				c = color.NRGBA{255, 255, 255, 255}
			}
			if math.Hypot(max(0, math.Abs(fx-168)-3), max(0, math.Abs(fy-60)-3)) <= 2 {
				c = color.NRGBA{25, 41, 81, 255}
			}
			b.base.Set(x, y, c)
		}
	}
	return b, nil
}
func (b *badgePainter) paintStop(im *image.RGBA, state stopVisual) {
	if state == stopNormal {
		return
	}
	px := func(n int) int { return goldenScale(n, b.dpi) }
	rect := image.Rect(px(148), px(40), px(188), px(80))
	radius := float64(px(9))
	bg := color.RGBA{R: 222, G: 52, B: 64, A: 255}
	if state == stopPressed {
		bg = color.RGBA{R: 176, G: 30, B: 43, A: 255}
	}
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			dx := math.Max(0, math.Max(float64(rect.Min.X)+radius-(float64(x)+0.5), (float64(x)+0.5)-(float64(rect.Max.X)-radius)))
			dy := math.Max(0, math.Max(float64(rect.Min.Y)+radius-(float64(y)+0.5), (float64(y)+0.5)-(float64(rect.Max.Y)-radius)))
			if math.Hypot(dx, dy) <= radius {
				im.SetRGBA(x, y, bg)
			}
		}
	}
	icon := image.Rect(px(164), px(56), px(172), px(64))
	draw.Draw(im, icon, &image.Uniform{C: color.RGBA{255, 255, 255, 255}}, image.Point{}, draw.Src)
}

func (b *badgePainter) paint(mode ControlMode, age, waiting time.Duration, stopped, reduced bool, stopState ...stopVisual) *image.RGBA {
	im := b.work
	copy(im.Pix, b.base.Pix)
	state := stopNormal
	if len(stopState) != 0 {
		state = stopState[0]
	}
	b.paintStop(im, state)
	px := func(n int) int { return goldenScale(n, b.dpi) }
	label := b.text[badgeIndex(mode, stopped)]
	draw.Draw(im, label.Rect.Add(image.Pt(px(14), px(48))), label, image.Point{}, draw.Over)
	blink, ink := badgeMotion(age, reduced)
	if ink > 0 {
		p := image.Pt((im.Rect.Dx()-b.body.Rect.Dx())/2, 0)
		if ink >= 1 {
			draw.Draw(im, b.body.Rect.Add(p), b.body, image.Point{}, draw.Over)
		} else {
			cut := uint16(ink * 65535)
			for i, t := range b.reveal {
				if t > cut || b.body.Pix[4*i+3] == 0 {
					continue
				}
				x, y := i%b.body.Rect.Dx(), i/b.body.Rect.Dx()
				q := image.Rect(p.X+x, y, p.X+x+1, y+1)
				draw.Draw(im, q, b.body, image.Pt(x, y), draw.Over)
			}
		}
	}
	size := float64(px(18))
	if !reduced {
		size *= .64 + .36*smoothUnit(float64(age-winkTime)/float64(114*time.Millisecond))
	}
	w, h := int(size*(1+.055*blink)+.5), max(1, int(size*(1-.66*blink)+.5))
	x, y := px(74)-w/2, px(9)-h/2
	xd.BiLinear.Scale(im, image.Rect(x, y, x+w, y+h), b.dot, b.dot.Rect, draw.Over, nil)
	if mode == ControlStandby && !reduced && waiting > IndicatorStandby-quietFade {
		a := uint32(255 * (1 - smoothUnit(float64(waiting-IndicatorStandby+quietFade)/float64(quietFade))))
		for i, v := range im.Pix {
			im.Pix[i] = uint8(uint32(v) * a / 255)
		}
	}
	return im
}
func badgeBGRA(im *image.RGBA) []byte {
	buf := make([]byte, len(im.Pix))
	for i := 0; i < len(buf); i += 4 {
		a := uint32(im.Pix[i+3])
		// UpdateLayeredWindow/AC_SRC_ALPHA consumes premultiplied BGRA.
		// Rounding avoids the bright fringe that straight-alpha RGB creates
		// around antialiased logo edges.
		buf[i] = byte((uint32(im.Pix[i+2])*a + 127) / 255)
		buf[i+1] = byte((uint32(im.Pix[i+1])*a + 127) / 255)
		buf[i+2] = byte((uint32(im.Pix[i])*a + 127) / 255)
		buf[i+3] = byte(a)
	}
	return buf
}
func badgeAnimating(start, waiting time.Time, reduced bool) bool {
	return !reduced && (time.Since(start) < openingTime+40*time.Millisecond || !waiting.IsZero() && time.Since(waiting) >= IndicatorStandby-quietFade)
}

func badgeBounds(b Bounds) image.Rectangle { return image.Rect(b.X, b.Y, b.X+b.Width, b.Y+b.Height) }

func badgeElapsed(start time.Time) time.Duration {
	if start.IsZero() {
		return 0
	}
	return time.Since(start)
}
