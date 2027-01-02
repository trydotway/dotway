package computer

import (
	"bytes"
	"image"
	"image/color"
	"testing"
	"time"
)

func TestGoldenStandbyScope(t *testing.T) {
	doc := Window{Controllable: true, ScopeID: "word", WindowID: "doc", RootOwnerID: "doc", PID: 7, Bounds: Bounds{Width: 900, Height: 600}}
	change := func(edit func(*Window)) Window {
		w := doc
		edit(&w)
		return w
	}
	for name, tc := range map[string]struct {
		w    Window
		want bool
	}{
		"same":             {doc, true},
		"moved":            {change(func(w *Window) { w.X, w.Width = 40, 700 }), true},
		"owned dialog":     {change(func(w *Window) { w.WindowID = "save" }), true},
		"sibling document": {change(func(w *Window) { w.WindowID, w.RootOwnerID = "doc2", "doc2" }), false},
		"other app":        {change(func(w *Window) { w.ScopeID = "browser" }), false},
		"protected":        {change(func(w *Window) { w.Controllable = false }), false},
		"unidentified":     {change(func(w *Window) { w.ScopeID = "" }), false},
		"no root, new id":  {change(func(w *Window) { w.WindowID, w.RootOwnerID = "x", "" }), false},
	} {
		if got := sameIndicatorScope(doc, tc.w); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}

func TestBadgeBGRAPremultipliesAlpha(t *testing.T) {
	im := image.NewRGBA(image.Rect(0, 0, 2, 1))
	im.Set(0, 0, color.NRGBA{R: 200, G: 100, B: 50, A: 128})
	im.SetRGBA(1, 0, color.RGBA{R: 3, G: 5, B: 11, A: 13})
	want := []byte{25, 50, 100, 128, 11, 5, 3, 13}
	if got := badgeBGRA(im); !bytes.Equal(got, want) {
		t.Fatalf("premultiplied BGRA=%v want %v", got, want)
	}
}

func TestBadgeStopHoverAndPressedAreDistinct(t *testing.T) {
	for _, dpi := range []int{96, 120, 144, 168, 192, 240} {
		b, err := newBadge(dpi)
		if err != nil {
			t.Fatal(err)
		}
		px := func(n int) int { return goldenScale(n, dpi) }
		normal := image.NewRGBA(b.base.Rect)
		copy(normal.Pix, b.paint(ControlStandby, time.Second, 0, false, true).Pix)
		center := image.Pt(px(168), px(60))
		if normal.RGBAAt(center.X, center.Y).R >= 100 || normal.RGBAAt(px(159), px(60)) != (color.RGBA{255, 255, 255, 255}) {
			t.Fatalf("dpi=%d: expected navy glyph on white disk", dpi)
		}
		square := image.Rect(px(163), px(55), px(173), px(65)).Inset(-1)
		var hover color.RGBA
		for _, state := range []stopVisual{stopHover, stopPressed} {
			frame := b.paint(ControlStandby, time.Second, 0, false, true, state)
			ink := frame.RGBAAt(center.X, center.Y)
			if ink.R <= ink.G || ink.R <= ink.B || ink.A != 255 || state == stopPressed && ink.R >= hover.R {
				t.Fatalf("dpi=%d: bad Stop ink %v in state %d", dpi, ink, state)
			}
			if state == stopHover {
				hover = ink
			}
			for y := 0; y < frame.Rect.Dy(); y++ {
				for x := 0; x < frame.Rect.Dx(); x++ {
					a, c := normal.RGBAAt(x, y), frame.RGBAAt(x, y)
					if a.A != c.A || a != c && (!image.Pt(x, y).In(square) || b.stopMask.AlphaAt(x, y).A == 0) {
						t.Fatalf("dpi=%d state=%d stray change at %d,%d", dpi, state, x, y)
					}
				}
			}
		}
		if !bytes.Equal(normal.Pix, b.paint(ControlStandby, time.Second, 0, false, true).Pix) {
			t.Fatalf("dpi=%d hover persisted after leave", dpi)
		}
	}
}

func TestBadgeDPIAssetsStayInsideNativeLayout(t *testing.T) {
	for _, dpi := range []int{96, 120, 144, 168, 192, 240} {
		layout, ok := goldenLayoutFor(image.Rect(-1200, 0, 2560, 1440), dpi)
		if !ok {
			t.Fatalf("layout rejected dpi=%d", dpi)
		}
		badge, err := newBadge(dpi)
		if err != nil {
			t.Fatalf("dpi=%d: %v", dpi, err)
		}
		px := func(n int) int { return goldenScale(n, dpi) }
		if a := badge.base.RGBAAt(px(20), px(59)).A; a < badgeSurfaceAlpha-10 || a > badgeSurfaceAlpha {
			t.Fatalf("dpi=%d text band alpha %d", dpi, a)
		}
		for _, corner := range []image.Point{{px(2), px(42)}, {px(186), px(42)}, {px(2), px(78)}, {px(186), px(78)}, {px(10), px(10)}} {
			if badge.base.RGBAAt(corner.X, corner.Y).A != 0 {
				t.Fatalf("dpi=%d opaque corner %v", dpi, corner)
			}
		}
		if badge.base.Bounds().Dx() != layout.chip.Dx() || badge.base.Bounds().Dy() != layout.chip.Dy() {
			t.Fatalf("dpi=%d badge=%v chip=%v", dpi, badge.base.Bounds(), layout.chip)
		}
	}
}

func TestSpec009TaskAwareBadgeUsesDynamicTitleWithoutChangingStop(t *testing.T) {
	badge, err := newBadge(96)
	if err != nil {
		t.Fatal(err)
	}
	genericFrame := badge.paintTask(ControlControlling, time.Second, 0, "", false, true)
	generic := append([]byte(nil), genericFrame.Pix...)
	stopSample := image.Pt(168, 60)
	genericStop := genericFrame.At(stopSample.X, stopSample.Y)

	firstFrame := badge.paintTask(ControlControlling, time.Second, 0, "Updating Cloudflare DNS", false, true)
	first := append([]byte(nil), firstFrame.Pix...)
	firstStop := firstFrame.At(stopSample.X, stopSample.Y)

	secondFrame := badge.paintTask(ControlControlling, time.Second, 0, "Reviewing AWS Bedrock access", false, true)
	second := append([]byte(nil), secondFrame.Pix...)
	secondStop := secondFrame.At(stopSample.X, stopSample.Y)

	if bytes.Equal(generic, first) || bytes.Equal(first, second) {
		t.Fatal("dynamic task title did not change rendered badge pixels")
	}
	// badgePainter deliberately reuses one work buffer, so snapshot each frame
	// above before painting the next one. Stop remains trusted local UI.
	if genericStop != firstStop || firstStop != secondStop {
		t.Fatal("task title changed the local Stop surface")
	}
}

func TestEmbeddedBadgeFontVietnamese(t *testing.T) {
	f, e := titleFont()
	if e != nil || !hasLetters(f, "ạơệộữỹĐđTiếng Việt") {
		t.Fatal("Inter must support Vietnamese", e)
	}
	f, e = badgeBold()
	if e != nil || !hasLetters(f, "ạơệộữỹĐđ") {
		t.Fatal("Inter semibold missing Vietnamese", e)
	}
	if interLicense == "" {
		t.Fatal("missing Inter license")
	}
}
