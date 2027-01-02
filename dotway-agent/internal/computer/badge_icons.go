package computer

import (
	"embed"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strings"
	"sync"

	xdraw "golang.org/x/image/draw"
)

// Tabler Icons 3.56.0, MIT. See brand/tabler/LICENSE.txt.
// Only locally embedded, reviewed identifiers are accepted. No SVG, URLs,
// filenames, code, or remote asset fetching from a model's request.
//
//go:embed brand/tabler/*.png brand/tabler/LICENSE.txt
var promptIcons embed.FS
var promptIconCache sync.Map

func promptIconAvailable(name string) bool {
	if name == "" {
		return true
	}
	if len(name) > 48 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return false
	}
	_, err := promptIcons.ReadFile("brand/tabler/" + name + ".png")
	return err == nil
}

// Render PNG's alpha in the approved badge foreground color, with native
// scaling. A uniform tint preserves the legibility of all brand/utility icons.
func paintBadgeIcon(dst *image.RGBA, name string, center image.Point, size int, tint color.NRGBA) {
	if name == "" || size <= 0 || !promptIconAvailable(name) {
		return
	}
	var src image.Image
	if cached, ok := promptIconCache.Load(name); ok {
		src = cached.(image.Image)
	} else {
		file, err := promptIcons.Open("brand/tabler/" + name + ".png")
		if err != nil {
			return
		}
		defer file.Close()
		img, err := png.Decode(file)
		if err != nil {
			return
		}
		b := img.Bounds()
		mask := image.NewAlpha(image.Rect(0, 0, b.Dx(), b.Dy()))
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				_, _, _, a := img.At(x+b.Min.X, y+b.Min.Y).RGBA()
				mask.SetAlpha(x, y, color.Alpha{A: byte(a >> 8)})
			}
		}
		promptIconCache.Store(name, mask)
		src = mask
	}
	scaled := image.NewAlpha(image.Rect(0, 0, size, size))
	xdraw.CatmullRom.Scale(scaled, scaled.Bounds(), src, src.Bounds(), draw.Src, nil)
	r := image.Rect(center.X-size/2, center.Y-size/2, center.X-size/2+size, center.Y-size/2+size)
	draw.DrawMask(dst, r, image.NewUniform(tint), image.Point{}, scaled, image.Point{}, draw.Over)
}
