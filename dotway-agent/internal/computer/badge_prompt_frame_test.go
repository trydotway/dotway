package computer

import (
	"bytes"
	"image"
	"testing"
	"time"
)

func TestNativeBadgePromptRender(t *testing.T) {
	p := goodPrompt()
	for _, dpi := range []int{96, 144, 192} {
		b, err := newBadge(dpi)
		if err != nil {
			t.Fatal(err)
		}
		g, ok := goldenPromptLayout(image.Rect(0, 0, 1920, 1080), dpi, p, b)
		if !ok {
			t.Fatal("prompt layout", dpi)
		}
		base := b.paintTask(ControlObserving, time.Second, 0, "Waiting for you", false, true)
		im := b.paintPrompt(base, p, g, time.Second, true)
		if im.Bounds().Size() != g.chip.Size() {
			t.Fatal("bad prompt size")
		}
		x := goldenPromptCancel(g, dpi)
		if !x.In(im.Bounds()) || x.Overlaps(g.stop) || goldenPromptChoice(x.Min.Add(image.Pt(2, 2)), g, dpi, len(p.Options)) != -1 {
			t.Fatal("invalid cancel target")
		}
		for i := 0; i < len(p.Options); i++ {
			r := goldenPromptRow(g, dpi, i, len(p.Options))
			if !r.In(im.Bounds()) || r.Overlaps(g.stop) || r.Overlaps(x) {
				t.Fatal("invalid hit area")
			}
		}
	}
}

func TestSelectionOutlineNoSquareCorners(t *testing.T) {
	for _, dpi := range []int{96, 144, 192} {
		px := func(n int) int { return goldenScale(n, dpi) }
		r := image.Rect(px(4), px(4), px(256), px(204))
		im := image.NewRGBA(image.Rect(0, 0, px(260), px(208)))
		paintPromptSelection(im, r, px(12), false)
		for _, p := range []image.Point{r.Min, {X: r.Max.X - 1, Y: r.Min.Y}, {X: r.Min.X, Y: r.Max.Y - 1}, r.Max.Sub(image.Pt(1, 1))} {
			if im.RGBAAt(p.X, p.Y).A != 0 {
				t.Fatal("selection corner must remain clear", dpi, p)
			}
		}
		c := im.RGBAAt(r.Min.X+r.Dx()/2, r.Min.Y+r.Dy()/2)
		if c.A != cardSurfaceAlpha || c.B <= c.R {
			t.Fatal("selection fill changed", dpi, c.A)
		}
	}
}

func TestPromptBubbleMotionOneShot(t *testing.T) {
	box := image.Rect(0, 0, 48, 48)
	render := func(age time.Duration, reduced bool) *image.RGBA {
		im := image.NewRGBA(box)
		paintPromptQuestionIcon(im, image.Pt(24, 24), 144, age, reduced)
		return im
	}
	a := render(promptExpandTime, false)
	b := render((promptExpandTime+promptIconAnimTime)/2, false)
	c := render(promptIconAnimTime, false)
	d := render(promptIconAnimTime+time.Second, false)
	e := render(0, true)
	if bytes.Equal(a.Pix, b.Pix) || bytes.Equal(b.Pix, c.Pix) {
		t.Fatal("icon never animated")
	}
	if !bytes.Equal(c.Pix, d.Pix) || !bytes.Equal(d.Pix, e.Pix) {
		t.Fatal("icon did not settle or reduced motion differs")
	}
}

// The strokes stay solid through the whole motion of the question icon.
func TestPromptBubbleHasNoHoles(t *testing.T) {
	ink := func(age time.Duration) (sum int) {
		im := image.NewRGBA(image.Rect(0, 0, 96, 96))
		paintPromptQuestionIcon(im, image.Pt(48, 48), 288, age, false)
		for i := 3; i < len(im.Pix); i += 4 {
			sum += int(im.Pix[i])
		}
		return sum
	}
	first := ink(promptExpandTime)
	for age := promptExpandTime; age <= promptIconAnimTime; age += 20 * time.Millisecond {
		if now := ink(age); now < first*95/100 {
			t.Errorf("at %s the icon has %d%% of its ink", age, now*100/first)
		}
	}
}

func TestPromptRevealProgress(t *testing.T) {
	b, e := newBadge(96)
	if e != nil {
		t.Fatal(e)
	}
	p := goodPrompt()
	g, ok := goldenPromptLayout(image.Rect(0, 0, 1920, 1080), 96, p, b)
	if !ok {
		t.Fatal("layout")
	}
	base := b.paintTask(ControlObserving, time.Second, 0, "Waiting", false, true)
	early := b.paintPrompt(base, p, g, promptExpandTime/4, false)
	middle := b.paintPrompt(base, p, g, promptExpandTime/2, false)
	final := b.paintPrompt(base, p, g, promptExpandTime, false)
	if bytes.Equal(early.Pix, middle.Pix) || bytes.Equal(middle.Pix, final.Pix) {
		t.Fatal("no progressive reveal")
	}
	point := image.Pt(g.chip.Dx()/2, g.chip.Dy()-15)
	if early.RGBAAt(point.X, point.Y).A != 0 || final.RGBAAt(point.X, point.Y).A == 0 {
		t.Fatal("reveal starts fully expanded")
	}
}
