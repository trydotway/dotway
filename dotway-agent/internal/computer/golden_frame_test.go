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
	im := image.NewRGBA(image.Rect(0, 0, 1, 1))
	im.SetRGBA(0, 0, color.RGBA{R: 200, G: 100, B: 50, A: 128})
	got := badgeBGRA(im)
	want := []byte{25, 50, 100, 128}
	if !bytes.Equal(got, want) {
		t.Fatalf("premultiplied BGRA=%v want %v", got, want)
	}
}

func TestBadgeStopHoverAndPressedAreDistinct(t *testing.T) {
	badge, err := newBadge(96)
	if err != nil {
		t.Fatal(err)
	}
	sample := image.Pt(154, 44)
	normal := color.RGBAModel.Convert(badge.paint(ControlControlling, time.Second, 0, false, true).At(sample.X, sample.Y)).(color.RGBA)
	hover := color.RGBAModel.Convert(badge.paint(ControlControlling, time.Second, 0, false, true, stopHover).At(sample.X, sample.Y)).(color.RGBA)
	pressed := color.RGBAModel.Convert(badge.paint(ControlControlling, time.Second, 0, false, true, stopPressed).At(sample.X, sample.Y)).(color.RGBA)
	if hover.R <= hover.G || hover.R <= hover.B || hover == normal {
		t.Fatalf("hover is not visibly red/distinct: normal=%v hover=%v", normal, hover)
	}
	if pressed == hover || pressed.R >= hover.R {
		t.Fatalf("pressed state is not visibly stronger: hover=%v pressed=%v", hover, pressed)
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
		if badge.base.Bounds().Dx() != layout.chip.Dx() || badge.base.Bounds().Dy() != layout.chip.Dy() {
			t.Fatalf("dpi=%d badge=%v chip=%v", dpi, badge.base.Bounds(), layout.chip)
		}
	}
}
