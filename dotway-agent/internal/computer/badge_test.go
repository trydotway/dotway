package computer

import (
	"bytes"
	"image"
	"testing"
	"time"
)

func TestBadgePhysicalLayoutAndStop(t *testing.T) {
	for _, dpi := range []int{96, 120, 144, 192, 240} {
		for _, origin := range []image.Point{{0, 0}, {-1920, -200}, {2560, 90}} {
			m := image.Rect(0, 0, 1920, 1080).Add(origin)
			g, ok := goldenLayoutFor(m, dpi)
			if !ok || !g.chip.In(m) || g.chip.Dx() >= m.Dx()/2 || !g.stop.Add(g.chip.Min).In(g.chip) || g.stop.Dx() < goldenScale(39, dpi) {
				t.Fatalf("badge %v", g)
			}
			if dx := g.chip.Min.X + g.chip.Max.X - m.Min.X - m.Max.X; dx > 1 || dx < -1 {
				t.Fatal("not centered")
			}
			for _, p := range []image.Point{{-50000, -50000}, {50000, 50000}, g.chip.Min} {
				at := g.clamp(p)
				if !g.stop.Add(at).In(m) {
					t.Fatal("Stop offscreen after drag")
				}
			}
		}
	}
	if _, ok := goldenLayoutFor(image.Rect(0, 0, 180, 120), 96); ok {
		t.Fatal("must reject clipped badge")
	}
}
func TestBadgeMotionAndGlass(t *testing.T) {
	if IndicatorStandby != 30*time.Second {
		t.Fatal("wrong standby")
	}
	last := 0.
	n := 0
	winked := false
	for i := 0; i < 1000; i++ {
		blink, ink := badgeMotion(time.Duration(i)*time.Millisecond, false)
		if blink > 0 && !winked {
			n++
		}
		winked = blink > 0
		if ink < last || i < 120 && ink != 0 || i >= 600 && ink != 1 {
			t.Fatalf("invalid stroke at %d", i)
		}
		last = ink
	}
	if n != 1 {
		t.Fatal(n)
	}
	if b, i := badgeMotion(0, true); b != 0 || i != 1 {
		t.Fatal("reduced motion")
	}
	b, e := newBadge(96)
	if e != nil {
		t.Fatal(e)
	}
	a := b.paint(ControlControlling, 0, 0, false, false)
	if v := a.RGBAAt(168, 60); v.A != 255 || v.R >= 100 {
		t.Fatal("no initial stop glyph")
	}
	if v := a.RGBAAt(159, 60); v.R < 240 || v.A != 255 {
		t.Fatal("no initial white stop disk")
	}
	if v := a.RGBAAt(14, 60); v.A == 0 || v.A == 255 {
		t.Fatal("expected translucent glass")
	}
	if a.RGBAAt(0, 0).A != 0 {
		t.Fatal("nontransparent corner")
	}
	full := append([]byte(nil), b.paint(ControlControlling, time.Second, 0, false, false).Pix...)
	idle := b.paint(ControlStandby, 5*time.Second, time.Second, false, false)
	if bytes.Equal(idle.Pix, full) || !bytes.Equal(idle.Pix[:idle.Stride*40], full[:idle.Stride*40]) {
		t.Fatal("waiting must only change the label")
	}
	if !bytes.Equal(full, b.paint(ControlControlling, 9*time.Second, 0, false, false).Pix) {
		t.Fatal("opening replayed")
	}
	if b.paint(ControlStandby, time.Minute, IndicatorStandby-100*time.Millisecond, false, false).RGBAAt(159, 60).A > 100 {
		t.Fatal("missing fade")
	}
	if goldenStatus(ControlControlling, false) != "Đang điều khiển" || goldenStatus(ControlStandby, false) != "Đang chờ" || goldenStatus(ControlObserving, false) != "Đang quan sát" || goldenStatus(ControlStandby, true) != "Đã dừng" {
		t.Fatal("status vocabulary")
	}
}
