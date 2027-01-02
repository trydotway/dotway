package computer

import (
	"image"
	"image/color"
	"image/draw"
	"math"
	"testing"
	"time"
)

// contrastRatio of WCAG 2.2.
func contrastRatio(a, b color.RGBA) float64 {
	light := func(c color.RGBA) float64 {
		f := func(v uint8) float64 {
			x := float64(v) / 255
			if x <= .04045 {
				return x / 12.92
			}
			return math.Pow((x+.055)/1.055, 2.4)
		}
		return .2126*f(c.R) + .7152*f(c.G) + .0722*f(c.B)
	}
	x, y := light(a), light(b)
	return (max(x, y) + .05) / (min(x, y) + .05)
}

// The text stays readable on whatever is behind the badge. Black and white are
// the ends: every other window lies between them. The shade around the letters
// is left out, it only adds to this.
func TestBadgeTextIsReadableOnEveryBackground(t *testing.T) {
	least := func(t *testing.T, surface *image.RGBA, area image.Rectangle, ink color.RGBA) (worst float64) {
		t.Helper()
		worst = 99
		for _, behind := range []color.Color{color.White, color.Black} {
			screen := image.NewRGBA(surface.Rect)
			draw.Draw(screen, screen.Rect, image.NewUniform(behind), image.Point{}, draw.Src)
			draw.Draw(screen, screen.Rect, surface, image.Point{}, draw.Over)
			for y := area.Min.Y; y < area.Max.Y; y++ {
				for x := area.Min.X; x < area.Max.X; x++ {
					worst = min(worst, contrastRatio(ink, screen.RGBAAt(x, y)))
				}
			}
		}
		return worst
	}
	for _, dpi := range []int{96, 120, 144, 168, 192} {
		px := func(n int) int { return goldenScale(n, dpi) }
		for _, solid := range []bool{false, true} {
			b, err := newBadge(dpi)
			if err != nil {
				t.Fatal(err)
			}
			b.setSolid(solid)
			want := 4.5
			if solid {
				want = 7
				if a := b.base.RGBAAt(px(60), px(60)).A; a != 255 {
					t.Errorf("dpi %d: the surface still lets %d of 255 through", dpi, 255-a)
				}
			}
			title, status := image.Rect(px(14), px(48), px(150), px(64)), image.Rect(px(14), px(65), px(150), px(77))
			first, second := least(t, b.base, title, badgeInk), least(t, b.base, status, badgeSecondInk)
			t.Logf("dpi %d solid %t: title %.1f, status %.1f", dpi, solid, first, second)
			if first < want || second < want {
				t.Error("less than", want)
			}
			p := goodPrompt()
			g, ok := goldenPromptLayout(image.Rect(0, 0, 4000, 3000), dpi, p, b)
			if !ok {
				t.Fatal("layout")
			}
			// A row under the pointer is the lightest part of a card. Its right
			// half carries no text.
			card := b.paintPrompt(b.paint(ControlObserving, time.Minute, 0, false, true), p, g, time.Minute, true, 0)
			row := goldenPromptRow(g, dpi, 0, len(p.Options)).Inset(px(4))
			row.Min.X = row.Max.X - px(40)
			if got := least(t, card, row, badgeInk); got < 4.5 {
				t.Errorf("dpi %d solid %t: row under the pointer %.2f", dpi, solid, got)
			}
			note := image.Rect(px(20), g.chip.Dy()-px(8), px(200), g.chip.Dy()-px(6))
			if got := least(t, card, note, badgeSecondInk); got < want {
				t.Errorf("dpi %d solid %t: card %.2f", dpi, solid, got)
			}
			if solid && card.RGBAAt(px(100), g.chip.Dy()-px(7)).A != 255 {
				t.Errorf("dpi %d: the card is not solid", dpi)
			}
		}
	}
}

func TestSoftenMaskKeepsTheAmountOfInk(t *testing.T) {
	m := image.NewAlpha(image.Rect(-3, -2, 30, 20))
	m.SetAlpha(12, 9, color.Alpha{A: 255})
	softenMask(m, 1)
	if got := m.AlphaAt(12, 9).A; got == 0 || got == 255 || m.AlphaAt(14, 9).A == 0 || m.AlphaAt(15, 9).A != 0 {
		t.Fatalf("centre %d, two away %d, three away %d", got, m.AlphaAt(14, 9).A, m.AlphaAt(15, 9).A)
	}
	if m.AlphaAt(10, 9) != m.AlphaAt(14, 9) || m.AlphaAt(12, 7) != m.AlphaAt(12, 11) {
		t.Fatal("the shade is not even")
	}
}
