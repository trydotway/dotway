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
	"sync/atomic"
	"time"

	xd "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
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

// Inter 4.1 static TrueType, distributed under SIL OFL 1.1.
// Embedded so native Windows, Linux and macOS use identical glyphs.
//
//go:embed brand/Inter-Regular.ttf
var interRegular []byte

//go:embed brand/Inter-SemiBold.ttf
var interSemiBold []byte

//go:embed brand/Inter-LICENSE.txt
var interLicense string

var badgeFont = sync.OnceValues(func() (*opentype.Font, error) {
	return opentype.Parse(interRegular)
})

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

// The look of the badge and of its card on every system: the blue of the RC30
// badge, which was 174 of 255 dense. It is denser here, just enough that the text
// keeps a contrast of 4.5:1 or better on any window behind it, also a white one
// (WCAG 2.2, 1.4.3). Nothing here reads the screen.
const (
	badgeSurfaceAlpha = 200
	cardSurfaceAlpha  = 220
)

var (
	badgeBlue      = color.RGBA{R: 27, G: 48, B: 103, A: 255}
	badgeInk       = color.RGBA{R: 255, G: 255, B: 255, A: 255}
	badgeSecondInk = color.RGBA{R: 245, G: 248, B: 255, A: 255}
	badgeTextShade = color.NRGBA{R: 8, G: 13, B: 28, A: 200}
)

// softenMask blurs a mask in place: two passes of a box, by rows and columns.
func softenMask(m *image.Alpha, radius int) {
	w, h := m.Rect.Dx(), m.Rect.Dy()
	line := make([]uint8, max(w, h))
	blur := func(at, step, n int) {
		sum := 0
		for i := range n {
			line[i] = m.Pix[at+i*step]
			if i < radius {
				sum += int(line[i])
			}
		}
		for i := range n {
			if i+radius < n {
				sum += int(line[i+radius])
			}
			if i > radius {
				sum -= int(line[i-radius-1])
			}
			m.Pix[at+i*step] = uint8(sum / (2*radius + 1))
		}
	}
	for range 2 {
		for y := range h {
			blur(y*m.Stride, 1, w)
		}
		for x := range w {
			blur(x, m.Stride, h)
		}
	}
}

// writeBadgeText writes one line with a soft shade around the letters, which
// quiets what shows through the surface next to them.
func writeBadgeText(dst draw.Image, face font.Face, dot fixed.Point26_6, text string, ink color.Color) {
	radius := max(1, (face.Metrics().Height.Ceil()+7)/15)
	bounds, _ := (&font.Drawer{Face: face, Dot: dot}).BoundString(text)
	r := image.Rect(bounds.Min.X.Floor(), bounds.Min.Y.Floor(), bounds.Max.X.Ceil(), bounds.Max.Y.Ceil()).Inset(-4 * radius)
	shade := image.NewAlpha(r)
	(&font.Drawer{Dst: shade, Src: image.Opaque, Face: face, Dot: dot}).DrawString(text)
	softenMask(shade, radius)
	for i, v := range shade.Pix {
		shade.Pix[i] = uint8(min(255, int(v)*9/5))
	}
	draw.DrawMask(dst, r, image.NewUniform(badgeTextShade), image.Point{}, shade, r.Min, draw.Over)
	(&font.Drawer{Dst: dst, Src: image.NewUniform(ink), Face: face, Dot: dot}).DrawString(text)
}

type stopVisual uint8

const (
	stopNormal stopVisual = iota
	stopHover
	stopPressed
)

type badgePainter struct {
	vietnamese                                    *atomic.Bool
	forceEnglish, lastEnglish                     bool
	solid                                         bool // the person wants no transparency, or high contrast
	stopMask                                      *image.Alpha
	dpi                                           int
	base, body, dot, work                         *image.RGBA
	titleFace, stateFace, questionFace, labelFace font.Face
	reveal                                        []uint16
}

func scalePiece(im image.Image, src image.Rectangle, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xd.CatmullRom.Scale(dst, dst.Bounds(), im, src, draw.Src, nil)
	return dst
}
func (b *badgePainter) english() bool {
	return b.forceEnglish || (b.vietnamese != nil && !b.vietnamese.Load())
}

var badgeBold = sync.OnceValues(func() (*opentype.Font, error) { return opentype.Parse(interSemiBold) })

func newBadge(dpi int) (*badgePainter, error) {
	assets, err := badgeAssets()
	if err != nil {
		return nil, err
	}
	px := func(n int) int { return goldenScale(n, dpi) }
	b := &badgePainter{dpi: dpi}
	titleData, err := titleFont()
	if err != nil {
		return nil, err
	}
	b.titleFace, err = opentype.NewFace(titleData, &opentype.FaceOptions{Size: 9, DPI: float64(dpi), Hinting: font.HintingFull})
	if err != nil {
		return nil, err
	}
	qData, qErr := badgeBold()
	if qErr != nil {
		return nil, qErr
	}
	b.questionFace, err = opentype.NewFace(qData, &opentype.FaceOptions{Size: 9, DPI: float64(dpi), Hinting: font.HintingFull})
	if err != nil {
		return nil, err
	}
	b.stateFace, err = opentype.NewFace(qData, &opentype.FaceOptions{Size: 7.5, DPI: float64(dpi), Hinting: font.HintingFull})
	if err != nil {
		return nil, err
	}
	b.labelFace, err = opentype.NewFace(qData, &opentype.FaceOptions{Size: 9.5, DPI: float64(dpi), Hinting: font.HintingFull})
	if err != nil {
		return nil, err
	}
	b.base = image.NewRGBA(image.Rect(0, 0, px(188), px(84)))
	b.work = image.NewRGBA(b.base.Rect)
	b.body = scalePiece(assets[0], assets[0].Bounds(), px(68), px(44))
	b.dot = scalePiece(assets[0], image.Rect(47, 0, 219, 171), px(18), px(18))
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
	b.paintSurface()
	return b, nil
}

// setSolid follows the setting of the system for less transparency or more
// contrast.
func (b *badgePainter) setSolid(on bool) {
	if on != b.solid {
		b.solid = on
		b.paintSurface()
	}
}

func (b *badgePainter) paintSurface() {
	px := func(n int) int { return goldenScale(n, b.dpi) }
	clear(b.base.Pix)
	// Keep the pill translucent even when the compositor supplies no material.
	// All distances are logical pixels. Feather edges by one physical pixel.
	s := float64(b.dpi) / 96
	b.stopMask = image.NewAlpha(image.Rect(px(162), px(54), px(174), px(66)))
	for y := 0; y < b.base.Rect.Dy(); y++ {
		for x := 0; x < b.base.Rect.Dx(); x++ {
			fx, fy := (float64(x)+.5)/s, (float64(y)+.5)/s
			d := 20 - math.Hypot(max(0, math.Abs(fx-94)-74), fy-60)
			coverage := unit(.5 + d*s)
			if coverage == 0 {
				continue
			}

			// A fine specular rim and two soft highlights leave the text band dark.
			rim := unit(.5 + (.88-d)*s)
			top, bottom := math.Exp(-math.Abs(fy-40)/5), math.Exp(-math.Abs(fy-80)/3)
			v := unit(.27*top + .19*bottom + .055*math.Cos(fx/25) + .69*rim)
			a := (badgeSurfaceAlpha - 22*top - 16*bottom + 33*rim) * coverage
			if b.solid {
				a = 255 * coverage
			}
			b.base.Set(x, y, color.NRGBA{badgeBlue.R + byte(186*v), badgeBlue.G + byte(177*v), badgeBlue.B + byte(152*v), byte(a + .5)})

			dx, dy := math.Abs(fx-168), math.Abs(fy-60)
			if disk := unit(.5 + (13.2-math.Hypot(dx, dy))*s); disk > 0 {
				// Composite white over the tint, including the antialiased edge.
				c := b.base.RGBAAt(x, y)
				mix := func(v byte) byte { return byte(float64(v) + (255-float64(v))*disk + .5) }
				b.base.SetRGBA(x, y, color.RGBA{mix(c.R), mix(c.G), mix(c.B), mix(c.A)})
			}
			if image.Pt(x, y).In(b.stopMask.Rect) {
				// The 10x10 rounded glyph is independent of the 40x40 hit target.
				dist := 2 - math.Hypot(max(0, dx-3), max(0, dy-3))
				b.stopMask.SetAlpha(x, y, color.Alpha{A: byte(255*unit(.5+dist*s) + .5)})
			}
		}
	}
}

func (b *badgePainter) paintStop(im *image.RGBA, state stopVisual) {
	ink := color.RGBA{25, 41, 81, 255}
	switch state {
	case stopHover:
		ink = color.RGBA{244, 59, 32, 255}
	case stopPressed:
		ink = color.RGBA{132, 10, 31, 255}
	}
	mask := b.stopMask
	draw.DrawMask(im, mask.Rect, image.NewUniform(ink), image.Point{}, mask, mask.Rect.Min, draw.Over)
}

func englishControlStatus(mode ControlMode, stopped bool) string {
	if stopped {
		return "Stopped"
	}
	switch mode {
	case ControlControlling:
		return "In control"
	case ControlStandby:
		return "Waiting"
	default:
		return "Observing"
	}
}

func truncateBadgeText(face font.Face, value string, maxWidth int) string {
	if face == nil || maxWidth <= 0 || font.MeasureString(face, value).Ceil() <= maxWidth {
		return value
	}
	const ellipsis = "..."
	if font.MeasureString(face, ellipsis).Ceil() > maxWidth {
		return ""
	}
	runes := []rune(value)
	for len(runes) > 0 {
		runes = runes[:len(runes)-1]
		candidate := string(runes) + ellipsis
		if font.MeasureString(face, candidate).Ceil() <= maxWidth {
			return candidate
		}
	}
	return ellipsis
}

func (b *badgePainter) paintDynamicText(im *image.RGBA, mode ControlMode, taskTitle string, stopped bool) {
	if taskTitle == "" || b.questionFace == nil || b.stateFace == nil {
		return
	}
	px := func(n int) int { return goldenScale(n, b.dpi) }
	title := truncateBadgeText(b.questionFace, drawableTitle(b.questionFace, taskTitle), px(136))
	writeBadgeText(im, b.questionFace, fixed.P(px(14), px(60)), title, badgeInk)
	writeBadgeText(im, b.stateFace, fixed.P(px(14), px(74)), b.status(mode, stopped), badgeSecondInk)
}

func (b *badgePainter) status(mode ControlMode, stopped bool) string {
	if b.lastEnglish {
		return englishControlStatus(mode, stopped)
	}
	return goldenStatus(mode, stopped)
}

func (b *badgePainter) paint(mode ControlMode, age, waiting time.Duration, stopped, reduced bool, stopState ...stopVisual) *image.RGBA {
	return b.paintTask(mode, age, waiting, "", stopped, reduced, stopState...)
}

func (b *badgePainter) paintTask(mode ControlMode, age, waiting time.Duration, taskTitle string, stopped, reduced bool, stopState ...stopVisual) *image.RGBA {
	b.lastEnglish = b.english()
	im := b.work
	copy(im.Pix, b.base.Pix)
	state := stopNormal
	if len(stopState) != 0 {
		state = stopState[0]
	}
	b.paintStop(im, state)
	px := func(n int) int { return goldenScale(n, b.dpi) }
	if taskTitle == "" {
		label := b.status(mode, stopped)
		width := font.MeasureString(b.labelFace, label).Round()
		writeBadgeText(im, b.labelFace, fixed.P(px(14)+(px(140)-width)/2, px(65)), label, badgeInk)
	} else {
		b.paintDynamicText(im, mode, taskTitle, stopped)
	}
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
		// image.RGBA already stores premultiplied channels. Applying alpha
		// again darkens the tint and the antialiased edges of the artwork.
		buf[i], buf[i+1], buf[i+2], buf[i+3] = im.Pix[i+2], im.Pix[i+1], im.Pix[i], im.Pix[i+3]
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
