package computer

import (
	"context"
	"hash/fnv"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// Every agent has a pointer of its own on the screen, in its own colour and
// with its name (Spec 014, FR-014-037). It is a picture that shows the person
// where which agent works. It is not an input device: clicks go through it, it
// never takes the focus, and the real pointer stays with the person.

// AgentIdentity says whose pointer it is. App comes from the Gateway, never
// from the arguments of a tool.
type AgentIdentity struct {
	Key  string // one pointer for each
	Name string // on the tag
	App  string // chooses the colour
	Stay time.Duration
}

type agentIdentityKey struct{}

func WithAgentIdentity(ctx context.Context, id AgentIdentity) context.Context {
	return context.WithValue(ctx, agentIdentityKey{}, id)
}

// AgentIdentityOf is the zero value for a call that shows no pointer.
func AgentIdentityOf(ctx context.Context) AgentIdentity {
	id, _ := ctx.Value(agentIdentityKey{}).(AgentIdentity)
	return id
}

const (
	pointerNameMost = 24
	pointerRest     = 4 * time.Second // then it steps back a little
	pointerFade     = 300 * time.Millisecond
	pointerRing     = 380 * time.Millisecond
	pointerGlide    = 32 * time.Millisecond // a third of the way is left after it
	pointerDrag     = 14 * time.Millisecond
	pointerQuiet    = 0.62 // how much of it one sees at rest
)

var pointerPalette = []color.RGBA{
	{124, 58, 237, 255}, // violet
	{15, 118, 110, 255}, // teal
	{219, 39, 119, 255}, // pink
	{21, 128, 61, 255},  // green
	{71, 85, 105, 255},  // slate
}

// agentColor is fixed for the apps that most people use, so that a colour
// always means the same one. Another app gets a colour that nobody has yet.
func agentColor(id AgentIdentity, taken []color.RGBA) color.RGBA {
	app := strings.ToLower(orName(id.App, id.Name))
	switch {
	case strings.Contains(app, "claude"), strings.Contains(app, "anthropic"):
		return color.RGBA{207, 90, 43, 255}
	case strings.Contains(app, "chatgpt"), strings.Contains(app, "openai"), strings.Contains(app, "codex"), app == "dot":
		return color.RGBA{37, 99, 235, 255}
	}
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(app + id.Key))
	first := int(sum.Sum32() % uint32(len(pointerPalette)))
	for i := range pointerPalette {
		c, free := pointerPalette[(first+i)%len(pointerPalette)], true
		for _, other := range taken {
			free = free && other != c
		}
		if free {
			return c
		}
	}
	return pointerPalette[first]
}

func orName(name, other string) string {
	if name == "" {
		return other
	}
	return name
}

var pointerFont = sync.OnceValues(func() (*opentype.Font, error) {
	if root := os.Getenv("SystemRoot"); root != "" {
		if raw, err := os.ReadFile(filepath.Join(root, "Fonts", "seguisb.ttf")); err == nil {
			if f, err := opentype.Parse(raw); err == nil && hasLetters(f, "ạơệộữỹĐđ") {
				return f, nil
			}
		}
	}
	return titleFont()
})

// pointerFrame is one moment of the picture. Equal frames look the same.
type pointerFrame struct {
	alpha uint8 // of the whole
	ring  uint8 // 1-255 while a click spreads
	down  bool  // a button is held
}

// pointerLook is the drawing for one colour, name and display scale.
type pointerLook struct {
	dpi  int
	ink  color.RGBA
	tip  image.Point // the place it points at, inside the picture
	body *image.RGBA
	work *image.RGBA
}

type vec struct{ x, y float64 }

// The outline of the arrow in units of 1/96 inch, from its tip.
var pointerArrow = []vec{{1.1, 1.1}, {7.6, 21.3}, {11.6, 12.3}, {21.0, 8.7}}

// outside is the distance to a polygon, negative inside of it.
func outside(p vec, shape []vec) float64 {
	d := math.Inf(1)
	sign := 1.0
	for i, j := 0, len(shape)-1; i < len(shape); j, i = i, i+1 {
		a, b := shape[i], shape[j]
		e, w := vec{b.x - a.x, b.y - a.y}, vec{p.x - a.x, p.y - a.y}
		t := unit((w.x*e.x + w.y*e.y) / (e.x*e.x + e.y*e.y))
		d = min(d, math.Hypot(w.x-e.x*t, w.y-e.y*t))
		if up := p.y >= a.y; up == (p.y < b.y) && up == (e.x*w.y > e.y*w.x) {
			sign = -sign
		}
	}
	return sign * d
}

func outsidePill(p vec, x, y, w, h, r float64) float64 {
	dx, dy := math.Abs(p.x-x-w/2)-w/2+r, math.Abs(p.y-y-h/2)-h/2+r
	return math.Hypot(max(dx, 0), max(dy, 0)) + min(max(dx, dy), 0) - r
}

// lay puts a colour over a pixel of premultiplied colours.
func lay(im *image.RGBA, x, y int, c color.RGBA, cover float64) {
	if cover <= 0 {
		return
	}
	i := im.PixOffset(x, y)
	pix := im.Pix[i : i+4 : i+4]
	for k, v := range [4]uint8{c.R, c.G, c.B, 255} {
		pix[k] = uint8(float64(v)*cover + float64(pix[k])*(1-cover) + .5)
	}
}

func newPointerLook(dpi int, ink color.RGBA, name string) (*pointerLook, error) {
	source, err := pointerFont()
	if err != nil {
		return nil, err
	}
	face, err := opentype.NewFace(source, &opentype.FaceOptions{Size: 8.5, DPI: float64(dpi), Hinting: font.HintingFull})
	if err != nil {
		return nil, err
	}
	defer face.Close()
	s := float64(dpi) / 96
	const (
		reach = 26.0 // room for the ring around the tip
		tagX  = reach + 16
		tagY  = reach + 21
		tagH  = 20.0
		pad   = 8.0
	)
	if runes := []rune(name); len(runes) > pointerNameMost {
		name = string(runes[:pointerNameMost])
	}
	name = truncateBadgeText(face, drawableTitle(face, name), int(130*s))
	tagW := 0.0
	if name != "" {
		tagW = float64(font.MeasureString(face, name).Ceil())/s + 2*pad
	}
	size := vec{max(2*reach, tagX+tagW+4), max(2*reach, tagY+tagH+5)}
	l := &pointerLook{dpi: dpi, ink: ink, tip: image.Pt(int(reach*s+.5), int(reach*s+.5)),
		body: image.NewRGBA(image.Rect(0, 0, int(math.Ceil(size.x*s)), int(math.Ceil(size.y*s))))}
	l.work = image.NewRGBA(l.body.Rect)
	white, shade := color.RGBA{255, 255, 255, 255}, color.RGBA{0, 0, 0, 255}
	edge := func(d float64) float64 { return unit(.5 - d*s) } // one pixel wide
	for y := range l.body.Rect.Dy() {
		for x := range l.body.Rect.Dx() {
			p := vec{(float64(x)+.5)/s - reach, (float64(y)+.5)/s - reach}
			arrow, below := outside(p, pointerArrow), outside(vec{p.x, p.y - 1.4}, pointerArrow)
			if tagW > 0 {
				tag := outsidePill(p, tagX-reach, tagY-reach, tagW, tagH, 9)
				fall := outsidePill(vec{p.x, p.y - 1.4}, tagX-reach, tagY-reach, tagW, tagH, 9)
				lay(l.body, x, y, shade, .26*math.Pow(unit(1-fall/4), 2))
				lay(l.body, x, y, white, edge(tag-1.1))
				lay(l.body, x, y, ink, edge(tag))
			}
			lay(l.body, x, y, shade, .34*math.Pow(unit(1-below/5), 2))
			lay(l.body, x, y, white, edge(arrow-2.1))
			lay(l.body, x, y, ink, edge(arrow-.6))
		}
	}
	text := font.Drawer{Dst: l.body, Src: image.White, Face: face,
		Dot: fixed.P(int((tagX+pad)*s+.5), int((tagY+14)*s+.5))}
	text.DrawString(name)
	return l, nil
}

// at draws one frame. The picture is valid until the next one.
func (l *pointerLook) at(f pointerFrame) *image.RGBA {
	im := l.work
	clear(im.Pix)
	if f.ring > 0 || f.down {
		s := float64(l.dpi) / 96
		radius, width, strength := 11.0, 2.0, .9
		if f.ring > 0 {
			t := float64(f.ring) / 255
			radius, width, strength = 5+19*(1-(1-t)*(1-t)), 3-1.6*t, 1-t*t
		}
		for y := range im.Rect.Dy() {
			for x := range im.Rect.Dx() {
				far := math.Hypot(float64(x)+.5-float64(l.tip.X), float64(y)+.5-float64(l.tip.Y)) / s
				if far > radius+width {
					continue
				}
				lay(im, x, y, l.ink, .16*strength*unit(.5+(radius-far)*s))
				lay(im, x, y, l.ink, strength*unit(.5+(width/2-math.Abs(far-radius))*s))
			}
		}
	}
	for i := 0; i < len(im.Pix); i += 4 {
		over := l.body.Pix[i : i+4 : i+4]
		if over[3] == 0 {
			continue
		}
		rest := 255 - uint32(over[3])
		for k, v := range over {
			im.Pix[i+k] = uint8(min(255, uint32(v)+(uint32(im.Pix[i+k])*rest+127)/255))
		}
	}
	if f.alpha != 255 {
		for i, v := range im.Pix {
			im.Pix[i] = uint8((uint32(v)*uint32(f.alpha) + 127) / 255)
		}
	}
	return im
}

// pointerAlpha is how much one sees of a pointer that has not moved for idle.
func pointerAlpha(idle, stay time.Duration) uint8 {
	a := 1.0
	if idle > pointerRest {
		a = 1 - (1-pointerQuiet)*smoothUnit(float64(idle-pointerRest)/float64(pointerFade))
	}
	if idle > stay {
		a *= 1 - smoothUnit(float64(idle-stay)/float64(pointerFade))
	}
	return uint8(a*255 + .5)
}

// closer moves a value towards its goal, by the share of the way that belongs
// to the time that has passed.
func closer(now, goal vec, passed, third time.Duration) (vec, bool) {
	left := math.Exp(-float64(passed) / float64(third))
	next := vec{goal.x + (now.x-goal.x)*left, goal.y + (now.y-goal.y)*left}
	if math.Hypot(goal.x-next.x, goal.y-next.y) < 1 {
		return goal, true
	}
	return next, false
}
