package computer

import (
	"image"
	"os"
	"testing"
	"time"
	"unsafe"
)

// This fixture draws into a real layered HWND without ever mapping it on
// the operator's desktop. It exercises the bitmap, drag and Stop paths only.
// Full display recording remains a separate opt-in acceptance test.
func TestWindowsBadgeHidden(t *testing.T) {
	if os.Getenv("DOTWAY_BADGE_HIDDEN_QA") != "1" {
		t.Skip("opt-in per-user Windows test")
	}
	end, err := beginWindows(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	if err := ensureGoldenClass(); err != nil {
		t.Fatal(err)
	}
	l := &windowsGoldenLease{mode: ControlControlling, stop: make(chan struct{}), started: time.Now()}
	defer l.cleanup()
	g, _ := goldenLayoutFor(image.Rect(0, 0, 1600, 900), 96)
	hwnd, err := l.newPopup(g.chip)
	if err != nil {
		t.Fatal(err)
	}
	p, e := newBadge(96)
	if e != nil {
		t.Fatal(e)
	}
	s := &goldenWindowState{lease: l, layout: g, brush: p, dpi: 96}
	goldenStates.Store(hwnd, s)
	for _, phase := range []time.Duration{0, 60 * time.Millisecond, 240 * time.Millisecond, time.Second} {
		l.started = time.Now().Add(-phase)
		if e := l.drawBadge(hwnd, s); e != nil {
			t.Fatal(e)
		}
	}
	if v, _, _ := goldenVisible.Call(hwnd); v != 0 {
		t.Fatal("fixture was visible")
	}
	getAttr := goldenDWM.NewProc("DwmGetWindowAttribute")
	if getAttr.Find() == nil {
		var backdrop uint32
		if hr, _, _ := getAttr.Call(hwnd, goldenDWMWA_SYSTEMBACKDROP_TYPE, uintptr(unsafe.Pointer(&backdrop)), unsafe.Sizeof(backdrop)); int32(hr) >= 0 && backdrop > 1 {
			t.Fatalf("system backdrop %d covers transparent logo window", backdrop)
		}
	}
	var affinity uint32
	if ok, _, e := goldenGetDisplayAffinity.Call(hwnd, uintptr(unsafe.Pointer(&affinity))); ok == 0 || affinity != 0 {
		t.Fatalf("unexpected capture policy %d %v", affinity, e)
	}
	send := user32.NewProc("SendMessageW")
	send.Call(hwnd, goldenWM_MOUSEMOVE, 0, 168|60<<16)
	if s.stopVisual != stopHover || s.dragging {
		t.Fatal("Stop hover did not stay local")
	}
	send.Call(hwnd, goldenWM_MOUSELEAVE, 0, 0)
	if s.stopVisual != stopNormal {
		t.Fatal("Stop hover persisted after leave")
	}
	send.Call(hwnd, goldenWM_LBUTTONDOWN, 1, 52|60<<16)
	send.Call(hwnd, goldenWM_MOUSEMOVE, 1, 92|100<<16)
	send.Call(hwnd, goldenWM_LBUTTONUP, 0, 52|60<<16)
	if dest := goldenBounds(hwnd).Min; dest != g.chip.Min.Add(image.Pt(40, 40)) {
		t.Fatalf("drag: %v", dest)
	}
	start := time.Now()
	send.Call(hwnd, goldenWM_LBUTTONDOWN, 1, 168|60<<16)
	select {
	case <-l.Stopped():
		t.Log("hidden HWND Stop", time.Since(start))
	default:
		t.Fatal("Stop not fenced on mouse down")
	}
	send.Call(hwnd, goldenWM_MOUSELEAVE, 0, 0)
	if s.stopVisual != stopPressed || s.dragging {
		t.Fatal("lost pressed glyph before teardown")
	}
	if e := l.paintMode(ControlControlling); e == nil {
		t.Fatal("reactivated after Stop")
	}
}

func TestBadgeGlassInsideStraightPill(t *testing.T) {
	for _, dpi := range []int{96, 120, 144, 168, 192, 240} {
		g, ok := goldenLayoutFor(image.Rect(-1920, -200, 0, 880), dpi)
		if !ok {
			t.Fatal(dpi)
		}
		s := goldenWindowState{dpi: dpi}
		px := func(n int) int { return goldenScale(n, dpi) }
		safe := image.Rect(px(20), px(41), px(168), px(79))
		for _, at := range []image.Point{g.chip.Min, g.clamp(image.Pt(-10000, -10000)), g.clamp(image.Pt(100, 100))} {
			if r := s.glassBounds(at); r.Empty() || !r.In(safe.Add(at)) || !r.In(g.monitor) {
				t.Fatalf("dpi=%d material outside pill %v", dpi, r)
			}
		}
	}
}
