package computer

import (
	"image"
	"image/color"
	"image/draw"
	"math"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
)

// Native layout is host-owned, never generated code. Keep the existing Stop
// control in the top badge and draw the transient choice card below it.
const promptExpandTime = 440 * time.Millisecond
const promptIconAnimTime = 1000 * time.Millisecond

func (b *badgePainter) promptLines(p BadgePrompt, limit int) ([]string, bool) {
	return wrapPrompt(b.questionFace, strings.ToUpper(p.Question), limit, 3)
}

// noteLines wraps the explanation to the full width of the card.
func (b *badgePainter) noteLines(p BadgePrompt, width int) ([]string, bool) {
	return wrapPrompt(b.titleFace, p.note, width-goldenScale(33+16, b.dpi), 6)
}

// noteHeight is zero for every prompt without an explanation.
func noteHeight(lines int) int {
	if lines == 0 {
		return 0
	}
	return 3 + 15*lines
}

func wrapPrompt(face font.Face, text string, limit, most int) ([]string, bool) {
	var lines []string
	line := ""
	for _, word := range strings.Fields(text) {
		if font.MeasureString(face, word).Ceil() > limit {
			return nil, false
		}
		next := strings.TrimSpace(line + " " + word)
		if line != "" && font.MeasureString(face, next).Ceil() > limit {
			lines = append(lines, line)
			line = word
		} else {
			line = next
		}
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines, len(lines) <= most
}
func goldenPromptLayout(m image.Rectangle, dpi int, p BadgePrompt, b *badgePainter) (goldenLayout, bool) {
	base, ok := goldenLayoutFor(m, dpi)
	count := len(p.Options)
	if !ok || count < 1 && !p.notice || count > 5 {
		return goldenLayout{}, false
	}
	px := func(n int) int { return goldenScale(n, dpi) }
	w := px(260)
	lines, valid := b.promptLines(p, w-px(76))
	if !valid {
		return goldenLayout{}, false
	}
	note, valid := b.noteLines(p, w)
	if !valid {
		return goldenLayout{}, false
	}
	h := px(84 + 13 + 17*len(lines) + noteHeight(len(note)) + 8 + 28*count + 9)
	x, y := m.Min.X+(m.Dx()-w)/2, m.Min.Y+px(18)
	offset := (w - base.chip.Dx()) / 2
	g := goldenLayout{monitor: m, chip: image.Rect(x, y, x+w, y+h), stop: base.stop.Add(image.Pt(offset, 0))}
	return g, g.chip.In(m)
}
func goldenPromptRow(g goldenLayout, dpi, i, count int) image.Rectangle {
	px := func(n int) int { return goldenScale(n, dpi) }
	y := g.chip.Dy() - px(9+28*count) + px(28*i)
	return image.Rect(px(12), y, g.chip.Dx()-px(12), y+px(26))
}
func goldenPromptCancel(g goldenLayout, dpi int) image.Rectangle {
	px := func(n int) int { return goldenScale(n, dpi) }
	return image.Rect(g.chip.Dx()-px(38), px(85), g.chip.Dx()-px(6), px(116))
}
func goldenPromptChoice(pt image.Point, g goldenLayout, dpi, count int) int {
	if pt.In(goldenPromptCancel(g, dpi)) {
		return -1
	}
	for i := 0; i < count; i++ {
		if pt.In(goldenPromptRow(g, dpi, i, count)) {
			return i
		}
	}
	return -2
}

// One small antialiased rounded rectangle; no external web or media runtime.
func promptRounded(dst *image.RGBA, r image.Rectangle, rad int, c color.NRGBA) {
	r = r.Intersect(dst.Bounds())
	radius := float64(rad)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			fx, fy := float64(x)+.5, float64(y)+.5
			dx := max(0, max(float64(r.Min.X)+radius-fx, fx-(float64(r.Max.X)-radius)))
			dy := max(0, max(float64(r.Min.Y)+radius-fy, fy-(float64(r.Max.Y)-radius)))
			coverage := unit(.5 + radius - math.Hypot(dx, dy))
			if coverage > 0 {
				dst.Set(x, y, color.NRGBA{R: c.R, G: c.G, B: c.B, A: byte(float64(c.A)*coverage + .5)})
			}
		}
	}
}

// A continuous rounded outline like the reference floating Windows widgets.
// The fill is the surface of the badge, a little denser for longer texts.
// One antialiased surface avoids the doubled edge of nested translucent fills.
func paintPromptSelection(dst *image.RGBA, r image.Rectangle, radius int, solid bool) {
	rr := float64(radius)
	if rr <= 0 {
		return
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			fx, fy := float64(x)+.5, float64(y)+.5
			dx := max(0, max(float64(r.Min.X)+rr-fx, fx-(float64(r.Max.X)-rr)))
			dy := max(0, max(float64(r.Min.Y)+rr-fy, fy-(float64(r.Max.Y)-rr)))
			// Superellipse corner provides a soft continuous transition into straight edges.
			dist := rr - math.Cbrt(dx*dx*dx+dy*dy*dy)
			coverage := unit(.5 + dist)
			if coverage <= 0 {
				continue
			}
			rim := unit(.75 - dist)
			// Subpixel highlight, not a visible second outline.
			a := cardSurfaceAlpha + 12*rim
			if solid {
				a = 255
			}
			dst.Set(x, y, color.NRGBA{R: badgeBlue.R + byte(90*rim), G: badgeBlue.G + byte(90*rim), B: badgeBlue.B + byte(86*rim), A: byte(a*coverage + .5)})
		}
	}
}

// A compact speech bubble with an animated question mark. Native vector
// geometry; no web engine, assets or animation dependencies. The one-shot
// motion settles without a loop, and is skipped when reduced motion is set.
func paintPromptQuestionIcon(dst *image.RGBA, origin image.Point, dpi int, age time.Duration, reduced bool) {
	t := 1.0
	if !reduced {
		t = unit(float64(age-promptExpandTime) / float64(promptIconAnimTime-promptExpandTime))
	}
	pulse := math.Sin(math.Pi * t)
	scale := (.95 + .09*pulse + .05*t) * float64(goldenScale(16, dpi)) / 24
	alpha := 207. + 46.*pulse + 25.*t
	// Outline of a gently rounded speech bubble with a short lower-left tail.
	// Separate question path, kept readable at native badge size.
	type point struct{ x, y float64 }
	outline := []point{{4, 21}, {5.4, 16.4}, {3.8, 13.6}, {3.3, 10.5}, {3.9, 7.5}, {5.7, 5.0}, {8.5, 3.3}, {12, 2.9}, {15.5, 3.3}, {18.3, 5.0}, {20.1, 7.5}, {20.7, 10.5}, {20.1, 13.8}, {18.3, 16.4}, {15.5, 18.1}, {12, 18.7}, {9.1, 18.3}, {4, 21}}
	question := []point{{9, 8.0}, {9.5, 6.8}, {11, 6.1}, {12.5, 6.1}, {14.0, 6.8}, {14.6, 8.0}, {14.3, 9.2}, {13.1, 10.2}, {12.0, 11.2}, {12, 12.4}}
	segDist := func(x, y float64, a, b point) float64 {
		dx, dy := b.x-a.x, b.y-a.y
		u := unit(((x-a.x)*dx + (y-a.y)*dy) / (dx*dx + dy*dy))
		return math.Hypot(x-a.x-u*dx, y-a.y-u*dy)
	}
	pad := goldenScale(11, dpi)
	for yy := origin.Y - pad; yy <= origin.Y+pad; yy++ {
		for xx := origin.X - pad; xx <= origin.X+pad; xx++ {
			x, y := (float64(xx)+.5-float64(origin.X))/scale+12, (float64(yy)+.5-float64(origin.Y))/scale+12
			d := math.Inf(1)
			for _, path := range [][]point{outline, question} {
				for i := 1; i < len(path); i++ {
					d = min(d, segDist(x, y, path[i-1], path[i]))
				}
			}
			d = min(d, math.Hypot(x-12, y-15.3))
			coverage := unit(.5 + (1.05-d)*scale)
			if coverage > 0 && image.Pt(xx, yy).In(dst.Bounds()) {
				// Mid-motion alpha passes 255. Unclamped it wrapped around and
				// left holes in the strokes.
				dst.Set(xx, yy, color.NRGBA{R: 245, G: 248, B: 255, A: byte(min(255, alpha*coverage+.5))})
			}
		}
	}
}

func (b *badgePainter) paintPrompt(base *image.RGBA, p BadgePrompt, g goldenLayout, age time.Duration, reduced bool, hover ...int) *image.RGBA {
	size := g.chip.Size()
	out := image.NewRGBA(image.Rectangle{Max: size})
	px := func(n int) int { return goldenScale(n, b.dpi) }
	offset := image.Pt((size.X-base.Bounds().Dx())/2, 0)
	// Preserve the original Dotway header, logo, Stop hitbox and exact renderer.
	// Only the dropdown has a glass reveal with the Modeinspect-inspired hover rows.
	card := image.Rect(px(4), px(84), size.X-px(4), size.Y-px(4))
	end := size.Y
	if !reduced {
		end = card.Min.Y + int(float64(size.Y-card.Min.Y)*smoothUnit(float64(age)/float64(promptExpandTime)))
	}
	if end > card.Min.Y+px(4) {
		shell := image.Rect(card.Min.X, card.Min.Y, card.Max.X, min(card.Max.Y, end-px(2)))
		radius := min(px(12), shell.Dy()/2)
		paintPromptSelection(out, shell, radius, b.solid)
	}
	panel := image.NewRGBA(out.Bounds())
	lines, _ := b.promptLines(p, size.X-px(76))
	if p.Icon == "" || p.Icon == "message-question" {
		paintPromptQuestionIcon(panel, image.Pt(px(20), px(100)), b.dpi, age, reduced)
	} else {
		paintBadgeIcon(panel, p.Icon, image.Pt(px(20), px(99)), px(17), color.NRGBA{R: 245, G: 248, B: 255, A: 255})
	}
	y := px(104)
	for _, line := range lines {
		writeBadgeText(panel, b.questionFace, fixed.P(px(33), y), line, badgeInk)
		y += px(17)
	}
	note, _ := b.noteLines(p, size.X)
	y += px(1)
	for _, line := range note {
		writeBadgeText(panel, b.titleFace, fixed.P(px(33), y), line, badgeSecondInk)
		y += px(15)
	}
	// A quiet hairline divides the AI question from the human's choices.
	if len(p.Options) > 0 {
		dividerY := goldenPromptRow(g, b.dpi, 0, len(p.Options)).Min.Y - px(4)
		draw.Draw(panel, image.Rect(px(13), dividerY, size.X-px(13), dividerY+1), image.NewUniform(color.NRGBA{R: 225, G: 234, B: 250, A: 60}), image.Point{}, draw.Src)
	}
	for i, o := range p.Options {
		row := goldenPromptRow(g, b.dpi, i, len(p.Options))
		if len(hover) > 0 && hover[0] == i {
			promptRounded(panel, row, px(8), color.NRGBA{R: 221, G: 232, B: 255, A: 70})
		}
		textX := row.Min.X + px(9)
		if o.Icon != "" {
			paintBadgeIcon(panel, o.Icon, image.Pt(textX+px(8), row.Min.Y+px(13)), px(17), color.NRGBA{R: 245, G: 248, B: 255, A: 255})
			textX += px(25)
		}
		writeBadgeText(panel, b.titleFace, fixed.P(textX, row.Min.Y+px(18)), o.Label, badgeInk)
	}
	cancel := goldenPromptCancel(g, b.dpi)
	if len(hover) > 0 && hover[0] == -1 {
		promptRounded(panel, cancel.Inset(px(4)), px(7), color.NRGBA{R: 221, G: 232, B: 255, A: 45})
	}
	// Visible 10-DIP cross; 32x31-DIP pointer target, outside the question text.
	cx, cy := (cancel.Min.X+cancel.Max.X)/2, (cancel.Min.Y+cancel.Max.Y)/2
	half := px(5)
	for yy := cy - half - 1; yy <= cy+half+1; yy++ {
		for xx := cx - half - 1; xx <= cx+half+1; xx++ {
			dx, dy := float64(xx-cx), float64(yy-cy)
			d := min(math.Abs(dx-dy), math.Abs(dx+dy)) / math.Sqrt2
			a := unit(float64(px(1))+.35-d) * unit(float64(half)+.55-max(math.Abs(dx), math.Abs(dy)))
			if a > 0 {
				panel.Set(xx, yy, color.NRGBA{R: 245, G: 248, B: 255, A: byte(255*a + .5)})
			}
		}
	}
	if reduced || age >= promptExpandTime {
		draw.Draw(out, out.Bounds(), panel, image.Point{}, draw.Over)
	} else if end > card.Min.Y+px(4) {
		// Reveal the text and options with the expanding surface instead of
		// popping them in on the last frame. Hit testing stays disabled until
		// the animation is complete.
		t := smoothUnit(unit((float64(age)/float64(promptExpandTime) - .12) / .88))
		clip := image.Rect(card.Min.X, card.Min.Y, card.Max.X, min(end-px(2), card.Max.Y))
		if !clip.Empty() {
			mask := image.NewUniform(color.Alpha{A: byte(t*255 + .5)})
			slide := int(float64(px(4)) * (1 - t))
			draw.DrawMask(out, clip, panel, clip.Min.Add(image.Pt(0, slide)), mask, image.Point{}, draw.Over)
		}
	}
	draw.Draw(out, base.Bounds().Add(offset), base, image.Point{}, draw.Over)
	return out
}

// Fail closed rather than clipping a potentially important word or choice.
func (b *badgePainter) promptFits(p BadgePrompt, g goldenLayout) bool {
	if _, ok := b.promptLines(p, g.chip.Dx()-goldenScale(76, b.dpi)); !ok {
		return false
	}
	if _, ok := b.noteLines(p, g.chip.Dx()); !ok {
		return false
	}
	limit := g.chip.Dx() - goldenScale(62, b.dpi)
	for _, o := range p.Options {
		rowLimit := limit
		if o.Icon != "" {
			rowLimit -= goldenScale(25, b.dpi)
		}
		if font.MeasureString(b.titleFace, o.Label).Ceil() > rowLimit {
			return false
		}
	}
	return true
}

// cardBrushes measure cards at all usual display scales. Making one is slow, and
// its fonts serve one caller at a time.
var cardBrushes struct {
	sync.Mutex
	made map[int]*badgePainter
}

// PromptCardFits reports whether every word of a card has its place at all
// usual display scales.
func PromptCardFits(p BadgePrompt) bool {
	cardBrushes.Lock()
	defer cardBrushes.Unlock()
	if cardBrushes.made == nil {
		cardBrushes.made = map[int]*badgePainter{}
	}
	for _, dpi := range []int{96, 120, 144, 168, 192} {
		brush := cardBrushes.made[dpi]
		if brush == nil {
			made, err := newBadge(dpi)
			if err != nil {
				return false
			}
			brush, cardBrushes.made[dpi] = made, made
		}
		g, ok := goldenPromptLayout(image.Rect(0, 0, goldenScale(1280, dpi), goldenScale(688, dpi)), dpi, p, brush)
		if !ok || !brush.promptFits(p, g) {
			return false
		}
	}
	return true
}
