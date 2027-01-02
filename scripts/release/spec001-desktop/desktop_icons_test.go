package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// The menu bar icon of macOS is the one-colour logo: square, the dot solid and
// the W only an outline of one even width.
func TestMenuBarIconIsTheOutlineLogo(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "dotway-desktop", "build", "darwin", "trayicon.png"))
	if err != nil {
		t.Fatal(err)
	}
	im, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if size := im.Bounds().Size(); size.X != 88 || size.Y != 88 { // halves exactly to 44 and 22 pixels
		t.Fatalf("the picture is %v, want 88 by 88", size)
	}
	// ink is how black a pixel is once the menu bar has made one pixel of by
	// by by pixels.
	ink := func(by, x, y int) float64 {
		sum := 0.
		for sy := y * by; sy < (y+1)*by; sy++ {
			for sx := x * by; sx < (x+1)*by; sx++ {
				_, _, _, a := im.At(sx, sy).RGBA()
				sum += float64(a) / 0xffff
			}
		}
		return sum / float64(by*by)
	}
	// Places in the 647 by 417 drawing of the logo.
	const scale, left, top, line = 85. / 647, 1, 17, 4.8
	for _, p := range [][2]float64{{133, 84}, {80, 84}, {133, 140}} {
		if a := ink(1, int(p[0]*scale+left), int(p[1]*scale+top)); a < .98 {
			t.Errorf("%v: %.2f, want the solid dot", p, a)
		}
	}
	for _, p := range [][2]float64{{500, 230}, {325, 180}, {160, 340}, {430, 330}, {10, 30}} {
		if a := ink(1, int(p[0]*scale+left), int(p[1]*scale+top)); a > .02 {
			t.Errorf("%v: %.2f, want it empty", p, a)
		}
	}
	// The ink across the line is its width. Places in the middle of the line all
	// around the W, each with the direction across the line.
	places := [][4]float64{{584, 168, -.88, -.47}, {487, 350, -.87, -.49}, {362, 369, .75, -.66}, {83, 355, .85, -.53}, {202, 243, .68, .73}, {271, 135, .73, .68}, {410, 172, -.73, .69}, {582, 16, -.11, .99}}
	for _, test := range []struct {
		by      int
		allowed float64
	}{{1, .03}, {2, .1}} { // 22 pixels are too few for this way to measure
		const step = .1
		pixel, reach := float64(test.by), line/2+1.5*float64(test.by)
		for _, p := range places {
			width := 0.
			for along := -4; along <= 4; along++ {
				for across := -reach; across <= reach; across += step {
					x := (p[0]*scale+left+p[2]*across+p[3]*float64(along)*pixel/4)/pixel - .5
					y := (p[1]*scale+top+p[3]*across-p[2]*float64(along)*pixel/4)/pixel - .5
					x0, y0 := int(math.Floor(x)), int(math.Floor(y))
					fx, fy := x-float64(x0), y-float64(y0)
					width += step / 9 * ((1-fy)*((1-fx)*ink(test.by, x0, y0)+fx*ink(test.by, x0+1, y0)) +
						fy*((1-fx)*ink(test.by, x0, y0+1)+fx*ink(test.by, x0+1, y0+1)))
				}
			}
			t.Logf("%d pixels, place %v: the line is %.2f pixels wide", 88/test.by, p[:2], width/pixel)
			if math.Abs(width/line-1) > test.allowed {
				t.Errorf("%d pixels, place %v: the line is %.2f pixels wide, want %.2f", 88/test.by, p[:2], width/pixel, line/pixel)
			}
		}
	}
}

// Every icon of the App is the colour logo, and its dot is round.
func TestDesktopIconsAreTheColourLogo(t *testing.T) {
	build := filepath.Join("..", "..", "..", "dotway-desktop", "build")
	read := func(name string) []byte {
		raw, err := os.ReadFile(filepath.Join(build, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	icons := map[string][]byte{"app": read("appicon.png"), "linux tray": read("linux/trayicon.png")}
	ico := read("windows/icon.ico")
	if len(ico) < 6 || !bytes.Equal(ico[:4], []byte{0, 0, 1, 0}) {
		t.Fatal("not a Windows icon")
	}
	sizes := map[int]bool{}
	for i := range int(binary.LittleEndian.Uint16(ico[4:])) {
		entry := ico[6+16*i:]
		size, at := binary.LittleEndian.Uint32(entry[8:]), binary.LittleEndian.Uint32(entry[12:])
		sizes[int(entry[0])] = true
		icons[fmt.Sprintf("windows %d", entry[0])] = ico[at : at+size]
	}
	for _, size := range []int{16, 20, 24, 32, 40, 48, 64, 128, 0} {
		if !sizes[size] {
			t.Errorf("no Windows icon of %d pixels (0 is 256)", size)
		}
	}
	icns := read("darwin/icons.icns")
	if string(icns[:4]) != "icns" || int(binary.BigEndian.Uint32(icns[4:])) != len(icns) {
		t.Fatal("not a macOS icon")
	}
	for at := 8; at < len(icns); {
		size := int(binary.BigEndian.Uint32(icns[at+4:]))
		icons["mac "+string(icns[at:at+4])] = icns[at+8 : at+size]
		at += size
	}
	packaged, err := stageDesktopIcon(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	icons["packaged"] = packaged
	for name, raw := range icons {
		im, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		size := im.Bounds().Dx()
		if size != im.Bounds().Dy() {
			t.Fatalf("%s: %v is not square", name, im.Bounds())
		}
		left, right, top, bottom := size, -1, size, -1
		for y := range size {
			for x := range size {
				c := color.NRGBAModel.Convert(im.At(x, y)).(color.NRGBA)
				if c.A > 127 && int(c.R)-int(c.B) > 120 { // the orange of the dot
					left, right, top, bottom = min(left, x), max(right, x), min(top, y), max(bottom, y)
				}
			}
		}
		if width, height := right-left+1, bottom-top+1; width < size/5 || max(width, height)-min(width, height) > 1+size/100 {
			t.Errorf("%s: the dot is %d by %d pixels", name, width, height)
		}
	}
}
