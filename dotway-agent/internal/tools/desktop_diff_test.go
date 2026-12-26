package tools

import (
	"fmt"
	"image"
	"image/color"
	"os"
	"slices"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
)

// The Spec012 sensitivity set: one small change is drawn at screen resolution,
// then both frames go through the real resize. A false "none" would let a model
// believe nothing happened, so none is allowed here.

type diffTheme struct {
	name             string
	back, text, line color.RGBA
}

var diffThemes = []diffTheme{
	{"light", color.RGBA{255, 255, 255, 255}, color.RGBA{20, 20, 20, 255}, color.RGBA{120, 120, 120, 255}},
	{"dark", color.RGBA{30, 30, 30, 255}, color.RGBA{212, 212, 212, 255}, color.RGBA{110, 110, 110, 255}},
	// WCAG AA minimum contrast for text, 4.5:1.
	{"low-contrast", color.RGBA{255, 255, 255, 255}, color.RGBA{118, 118, 118, 255}, color.RGBA{148, 148, 148, 255}},
}

type diffCase struct {
	name string
	want []frameChange
	draw func(*image.RGBA, diffTheme)
}

func diffCases() []diffCase {
	small, any := []frameChange{frameMinor}, []frameChange{frameMinor, frameMajor}
	cases := []diffCase{
		{"text caret", small, func(im *image.RGBA, c diffTheme) { fillRect(im, image.Rect(400, 300, 401, 316), c.text) }},
		{"checkbox tick", small, func(im *image.RGBA, c diffTheme) {
			for i := range 4 {
				fillRect(im, image.Rect(503+i, 406+i, 505+i, 407+i), c.text)
				fillRect(im, image.Rect(506+i, 409-i, 508+i, 410-i), c.text)
			}
		}},
		{"radio dot", small, func(im *image.RGBA, c diffTheme) { fillRect(im, image.Rect(603, 404, 608, 409), c.text) }},
		{"toggle", small, func(im *image.RGBA, _ diffTheme) {
			fillRect(im, image.Rect(700, 400, 740, 420), color.RGBA{0, 95, 184, 255})
		}},
		{"error line", small, func(im *image.RGBA, _ diffTheme) {
			drawLabel(im, 300, 520, "Password is required", color.RGBA{196, 43, 28, 255})
		}},
		{"focus ring", small, func(im *image.RGBA, _ diffTheme) {
			blue := color.RGBA{0, 95, 184, 255}
			fillRect(im, image.Rect(300, 600, 420, 601), blue)
			fillRect(im, image.Rect(300, 631, 420, 632), blue)
			fillRect(im, image.Rect(300, 600, 301, 632), blue)
			fillRect(im, image.Rect(419, 600, 420, 632), blue)
		}},
		{"button", small, func(im *image.RGBA, _ diffTheme) {
			fillRect(im, image.Rect(300, 640, 390, 672), color.RGBA{0, 95, 184, 255})
		}},
		{"application clock", small, func(im *image.RGBA, c diffTheme) { drawLabel(im, 1500, 60, "10:42:07", c.text) }},
		{"toast", any, func(im *image.RGBA, _ diffTheme) {
			fillRect(im, image.Rect(1540, 860, 1900, 1000), color.RGBA{0, 60, 120, 255})
		}},
		{"dialog", any, func(im *image.RGBA, c diffTheme) { fillRect(im, image.Rect(660, 340, 1260, 740), c.line) }},
	}
	for r := '!'; r <= '~'; r++ {
		cases = append(cases, diffCase{fmt.Sprintf("typed %q", r), small, func(im *image.RGBA, c diffTheme) {
			drawLabel(im, 411, 317, string(r), c.text)
		}})
	}
	return cases
}

// diffPage is a busy page so that a change is never on an empty frame.
func diffPage(size image.Point, theme diffTheme) *image.RGBA {
	im := image.NewRGBA(image.Rectangle{Max: size})
	fillRect(im, im.Rect, theme.back)
	for y := 80; y < size.Y-60; y += 220 {
		drawLabel(im, 40, y, "File Edit View Search 1234567890 Il1 O0", theme.text)
	}
	return im
}

func shrink(im *image.RGBA) *image.RGBA {
	w, h := targetSize(im.Rect.Dx(), im.Rect.Dy(), v2DefaultMaxEdge)
	return resizeArea(im, w, h)
}

// By default every printable character is typed only on the 4K screen, where it
// shrinks most. DOTWAY_SPEC012_FULL=1 types it on every screen.
func TestSpec012DiffSensitivity(t *testing.T) {
	full, total := os.Getenv("DOTWAY_SPEC012_FULL") == "1", 0
	for _, size := range []image.Point{{X: 1920, Y: 1080}, {X: 2560, Y: 1440}, {X: 3840, Y: 2160}, {X: 3440, Y: 1440}} {
		for _, theme := range diffThemes {
			before := shrink(diffPage(size, theme))
			page := diffPage(size, theme)
			clean := slices.Clone(page.Pix)
			for _, tc := range diffCases() {
				if !full && size.X != 3840 && strings.HasPrefix(tc.name, "typed") {
					continue
				}
				copy(page.Pix, clean)
				tc.draw(page, theme)
				got := diffFrames(before, shrink(page), nil)
				total++
				if !slices.Contains(tc.want, got.Change) {
					t.Errorf("%dx%d %s, %s: %s, want %v", size.X, size.Y, theme.name, tc.name, got.Change, tc.want)
				}
				if got.Change == frameMinor && got.Rect.Empty() || got.Change != frameMinor && !got.Rect.Empty() {
					t.Errorf("%s: %s with rectangle %v", tc.name, got.Change, got.Rect)
				}
			}
			if got := diffFrames(before, shrink(diffPage(size, theme)), nil); got.Change != frameSame {
				t.Errorf("%dx%d %s: an identical page is %s", size.X, size.Y, theme.name, got.Change)
			}
		}
	}
	t.Logf("%d comparisons, frames down to a third of the screen size", total)
}

func TestSpec012DiffRules(t *testing.T) {
	base := image.NewRGBA(image.Rect(0, 0, 100, 50))
	fillRect(base, base.Rect, color.RGBA{100, 100, 100, 255})
	with := func(r image.Rectangle, c color.RGBA) *image.RGBA {
		im := image.NewRGBA(base.Rect)
		copy(im.Pix, base.Pix)
		fillRect(im, r, c)
		return im
	}
	pixel := image.Rect(99, 49, 100, 50) // the last pixel, in a partial tile
	for _, tc := range []struct {
		name string
		next *image.RGBA
		mask []image.Rectangle
		want frameDiff
	}{
		{"30 is noise", with(base.Rect, color.RGBA{110, 110, 110, 255}), nil, frameDiff{Change: frameSame}},
		{"31 is a change", with(pixel, color.RGBA{111, 110, 110, 255}), nil, frameDiff{frameMinor, image.Rect(96, 48, 100, 50)}},
		{"darker counts too", with(pixel, color.RGBA{89, 90, 90, 255}), nil, frameDiff{frameMinor, image.Rect(96, 48, 100, 50)}},
		{"alpha is ignored", with(base.Rect, color.RGBA{100, 100, 100, 9}), nil, frameDiff{Change: frameSame}},
		{"everything", with(base.Rect, color.RGBA{0, 0, 0, 255}), nil, frameDiff{Change: frameMajor}},
		{"masked pixel", with(pixel, color.RGBA{0, 0, 0, 255}), []image.Rectangle{image.Rect(99, 0, 100, 50)}, frameDiff{Change: frameSame}},
		{"beside the mask", with(image.Rect(98, 49, 100, 50), color.RGBA{0, 0, 0, 255}), []image.Rectangle{image.Rect(99, 0, 100, 50)}, frameDiff{frameMinor, image.Rect(96, 48, 100, 50)}},
		{"another size", image.NewRGBA(image.Rect(0, 0, 100, 51)), nil, frameDiff{Change: frameUnknown}},
		{"no frame", nil, nil, frameDiff{Change: frameUnknown}},
	} {
		if got := diffFrames(base, tc.next, tc.mask); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
	// 160 rows are exactly a tenth of the frame, one more is above it.
	wide := image.NewRGBA(image.Rect(0, 0, 1600, 1600))
	for _, tc := range []struct {
		area image.Rectangle
		want frameChange
	}{
		{image.Rect(0, 0, 1600, 160), frameMinor},
		{image.Rect(0, 0, 1600, 161), frameMajor},
	} {
		next := image.NewRGBA(wide.Rect)
		fillRect(next, tc.area, color.White)
		if got := diffFrames(wide, next, nil).Change; got != tc.want {
			t.Errorf("area %v: %s, want %s", tc.area, got, tc.want)
		}
	}
}

func TestSpec012ShellBarMask(t *testing.T) {
	screen := computer.Bounds{Width: 1920, Height: 1080}
	second := computer.Bounds{X: 1920, Y: -200, Width: 2560, Height: 1440}
	one := []computer.Display{{ID: "1", Bounds: screen, Primary: true}}
	two := append(slices.Clone(one), computer.Display{ID: "2", Bounds: second})
	shell := func(x, y, w, h int) computer.Window {
		return computer.Window{Bounds: computer.Bounds{X: x, Y: y, Width: w, Height: h}, ShellSurface: true}
	}
	app := func(x, y, w, h int) computer.Window {
		return computer.Window{Bounds: computer.Bounds{X: x, Y: y, Width: w, Height: h}}
	}
	wallpaper := shell(0, 0, 1920, 1080)
	for _, tc := range []struct {
		name     string
		displays []computer.Display
		windows  []computer.Window
		clock    image.Rectangle // screen pixels that change
		want     frameChange
	}{
		{"bottom", one, []computer.Window{shell(0, 1032, 1920, 48), app(0, 0, 1920, 1032), wallpaper}, image.Rect(1840, 1045, 1900, 1060), frameSame},
		{"top", one, []computer.Window{shell(0, 0, 1920, 48), app(0, 48, 1920, 1032), wallpaper}, image.Rect(1840, 15, 1900, 30), frameSame},
		{"left", one, []computer.Window{shell(0, 0, 72, 1080), app(72, 0, 1848, 1080), wallpaper}, image.Rect(10, 1040, 60, 1055), frameSame},
		{"right", one, []computer.Window{shell(1848, 0, 72, 1080), app(0, 0, 1848, 1080), wallpaper}, image.Rect(1860, 1040, 1910, 1055), frameSame},
		{"content above the bar", one, []computer.Window{shell(0, 1032, 1920, 48), wallpaper}, image.Rect(100, 1015, 110, 1030), frameMinor},
		{"row touching the bar", one, []computer.Window{shell(0, 1032, 1920, 48), wallpaper}, image.Rect(100, 1031, 160, 1032), frameMinor},
		{"clock in an application", one, []computer.Window{shell(0, 1032, 1920, 48), wallpaper}, image.Rect(1840, 45, 1900, 60), frameMinor},
		{"auto-hidden bar", one, []computer.Window{shell(0, 1078, 1920, 48), app(0, 0, 1920, 1080)}, image.Rect(1840, 1045, 1900, 1060), frameMinor},
		{"auto-hidden bar shown", one, []computer.Window{shell(0, 1032, 1920, 48), app(0, 0, 1920, 1080)}, image.Rect(1840, 1045, 1900, 1060), frameSame},
		{"full-screen application over the bar", one, []computer.Window{app(0, 0, 1920, 1080), shell(0, 1032, 1920, 48)}, image.Rect(1840, 1045, 1900, 1060), frameMinor},
		{"flyout over the bar", one, []computer.Window{app(1500, 700, 420, 360), shell(0, 1032, 1920, 48)}, image.Rect(1840, 1045, 1900, 1058), frameMinor},
		{"wallpaper is never a mask", one, []computer.Window{wallpaper}, image.Rect(400, 400, 440, 440), frameMinor},
		{"application that is not shell", one, []computer.Window{app(0, 1032, 1920, 48)}, image.Rect(1840, 1045, 1900, 1060), frameMinor},
		{"second monitor bar", two, []computer.Window{shell(0, 1032, 1920, 48), shell(1920, 1192, 2560, 48)}, image.Rect(4300, 1205, 4400, 1225), frameSame},
		{"second monitor content", two, []computer.Window{shell(0, 1032, 1920, 48), shell(1920, 1192, 2560, 48)}, image.Rect(4300, 1045, 4400, 1065), frameMinor},
		{"wallpaper over two monitors", two, []computer.Window{shell(0, -200, 4480, 1440)}, image.Rect(4300, 1045, 4400, 1065), frameMinor},
	} {
		capture := image.Rectangle{}
		for _, d := range tc.displays {
			capture = capture.Union(boundsRect(d.Bounds))
		}
		before := image.NewRGBA(image.Rectangle{Max: capture.Size()})
		fillRect(before, before.Rect, color.RGBA{240, 240, 240, 255})
		after := image.NewRGBA(before.Rect)
		copy(after.Pix, before.Pix)
		fillRect(after, tc.clock.Sub(capture.Min), color.Black)
		small, next := shrink(before), shrink(after)
		mask := shellBarMask(tc.displays, tc.windows, capture, small.Rect.Dx(), small.Rect.Dy())
		if got := diffFrames(small, next, mask).Change; got != tc.want {
			t.Errorf("%s: %s, want %s (mask %v)", tc.name, got, tc.want, mask)
		}
	}
	if shellBarMask(one, []computer.Window{shell(0, 1032, 1920, 48)}, image.Rectangle{}, 1280, 720) != nil {
		t.Error("an empty capture has no mask")
	}
}

func BenchmarkSpec012Diff(b *testing.B) {
	page := shrink(diffPage(image.Pt(2560, 1440), diffThemes[0]))
	same := image.NewRGBA(page.Rect)
	copy(same.Pix, page.Pix)
	noisy := image.NewRGBA(page.Rect) // every pixel differs, none enough
	for i, v := range page.Pix {
		noisy.Pix[i] = uint8(max(0, int(v)-3))
	}
	for name, next := range map[string]*image.RGBA{"identical": same, "below-threshold": noisy, "other-page": noiseImage(page.Rect.Dx(), page.Rect.Dy(), 1)} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				diffFrames(page, next, nil)
			}
		})
	}
}
