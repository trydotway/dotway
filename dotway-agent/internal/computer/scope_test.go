package computer

import (
	"image"
	"image/color"
	"image/draw"
	"testing"
)

func TestDesktopScopedCompositionMasksForeignWindowsAndBackground(t *testing.T) {
	red := color.RGBA{R: 255, A: 255}
	green := color.RGBA{G: 255, A: 255}
	black := color.RGBA{A: 255}
	frame := func(w, h int, c color.Color) image.Image {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
		return img
	}
	// Negative monitor origin, foreign popup above the app, approved dialog
	// above that popup, plus wallpaper beyond the app.
	region := image.Rect(-4, -2, 4, 4)
	layers := []scopeLayer{
		{rect: image.Rect(0, 0, 1, 2), pixels: frame(1, 2, green)},
		{rect: image.Rect(-1, -1, 2, 2)},
		{rect: image.Rect(-3, -1, 2, 3), pixels: frame(5, 4, red)},
	}
	result := compositeScoped(region, layers)
	for y := region.Min.Y; y < region.Max.Y; y++ {
		for x := region.Min.X; x < region.Max.X; x++ {
			point := image.Pt(x, y)
			want := black
			switch {
			case point.In(layers[0].rect):
				want = green
			case point.In(layers[1].rect):
				want = black
			case point.In(layers[2].rect):
				want = red
			}
			if got := result.At(x-region.Min.X, y-region.Min.Y); got != want {
				t.Errorf("%v color = %v, want %v", point, got, want)
			}
		}
	}
}
