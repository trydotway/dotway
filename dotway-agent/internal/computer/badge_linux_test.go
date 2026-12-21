//go:build linux && !android

package computer

import (
	"context"
	"image"
	"os"
	"strings"
	"testing"
	"time"

	x "github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

// Opt-in only on a disposable authenticated Xvfb server. Never send events
// or take samples from a user's session.
func TestBadgeIsolatedX11(t *testing.T) {
	display := os.Getenv("DISPLAY")
	if display == "" || display != os.Getenv("DOTWAY_BADGE_XVFB") || !strings.Contains(os.Getenv("XAUTHORITY"), "xvfb-run.") {
		t.Skip("private Xvfb only")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	a, e := openX(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer a.close()
	if e := xtest.Init(a.conn); e != nil {
		t.Fatal(e)
	}
	// A bare Xvfb has no WM to focus xmessage. Only focus the named fixture.
	tree, err := x.QueryTree(a.conn, a.root).Reply()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range tree.Children {
		name, _ := a.property(id, "WM_NAME", x.AtomString, 100)
		if string(name) == "Dotway-V2-Fixture" {
			if err := x.SetInputFocusChecked(a.conn, x.InputFocusPointerRoot, id, x.TimeCurrentTime).Check(); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	time.Sleep(150 * time.Millisecond)
	target, e := a.activeWindowID()
	if e != nil || target <= 1 || target == a.root {
		t.Fatal("missing fixture focus", e)
	}
	win, e := a.describeWindow(target)
	if e != nil || win.Title != "Dotway-V2-Fixture" {
		t.Fatalf("wrong fixture title: %v", e)
	}
	d := x11{}
	lease, e := d.BeginControl(ctx, ControlIndicatorRequest{Mode: ControlControlling})
	if e != nil {
		t.Fatal(e)
	}
	l := lease.(*nativeBadge)
	defer l.Close()
	shot := func(r image.Rectangle) (int, int) {
		t.Helper()
		img, err := d.Capture(ctx, &r)
		if err != nil {
			t.Fatal(err)
		}
		orange, white := 0, 0
		for y := 0; y < img.Bounds().Dy(); y++ {
			for i := 0; i < img.Bounds().Dx(); i++ {
				r, g, b, _ := img.At(i, y).RGBA()
				if r > 49000 && g > 21000 && g < 49000 && b < 11000 {
					orange++
				}
				if r > 48000 && g > 47000 && b > 43500 {
					white++
				}
			}
		}
		return orange, white
	}
	event := func(typ, detail byte, p image.Point) {
		if err := xtest.FakeInputChecked(a.conn, typ, detail, 0, a.root, int16(p.X), int16(p.Y), 0).Check(); err != nil {
			t.Fatal(err)
		}
	}
	position := func() image.Point {
		tree, err := x.QueryTree(a.conn, a.root).Reply()
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range tree.Children {
			geo, e := x.GetGeometry(a.conn, x.Drawable(id)).Reply()
			if e == nil && geo.Width == 188 && geo.Height == 84 {
				name, _ := a.property(id, "WM_NAME", x.AtomString, 100)
				if string(name) == "Dotway Agent" {
					return image.Pt(int(geo.X), int(geo.Y))
				}
			}
		}
		return image.Pt(-1, -1)
	}
	at := position()
	if at.X < 0 {
		t.Fatal("missing mapped badge")
	}
	time.Sleep(850 * time.Millisecond)
	rect := image.Rect(0, 0, 188, 84).Add(at)
	orange, white := shot(rect)
	if orange < 70 || white < 600 {
		t.Fatalf("recording missing logo/label: orange=%d white=%d", orange, white)
	}
	if err := l.Present(ctx, ControlStandby); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := l.Present(ctx, ControlControlling); err != nil {
		t.Fatal(err)
	}
	if o, w := shot(rect); o < 70 || w < 600 {
		t.Fatalf("opening replayed: %d %d", o, w)
	}
	click := at.Add(image.Pt(52, 60))
	delta := image.Pt(65, 85)
	event(x.MotionNotify, 0, click)
	event(x.ButtonPress, 1, image.Point{})
	time.Sleep(60 * time.Millisecond)
	event(x.MotionNotify, 0, click.Add(delta))
	time.Sleep(85 * time.Millisecond)
	event(x.ButtonRelease, 1, image.Point{})
	time.Sleep(140 * time.Millisecond)
	if position() != at.Add(delta) {
		t.Fatalf("drag destination %v vs %v", position(), at.Add(delta))
	}
	if current, _ := a.activeWindowID(); current != target {
		t.Fatal("focus changed")
	}
	if o, w := shot(rect.Add(delta)); o < 70 || w < 600 {
		t.Fatalf("badge not recorded after drag %d %d", o, w)
	}
	event(x.MotionNotify, 0, at.Add(delta).Add(image.Pt(168, 60)))
	start := time.Now()
	event(x.ButtonPress, 1, image.Point{})
	event(x.ButtonRelease, 1, image.Point{})
	select {
	case <-l.Stopped():
	case <-time.After(250 * time.Millisecond):
		t.Fatal("native Stop did not cancel")
	}
	t.Logf("root pixels orange=%d white=%d drag=%v Stop=%v", orange, white, delta, time.Since(start))
	if e := l.Close(); e != nil {
		t.Fatal(e)
	}
	if position().X != -1 {
		t.Fatal("stuck window")
	}
}

func TestGNOMEOverviewBlocksBadge(t *testing.T) {
	if os.Getenv("DOTWAY_TEST_OVERVIEW") != "1" {
		t.Skip("private GNOME Overview only")
	}
	bus, _, err := gnomeBadgeSettings()
	if bus != nil {
		bus.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "GNOME Overview") {
		t.Fatalf("expected Overview guard, got %v", err)
	}
}
