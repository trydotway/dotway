//go:build linux && !android && cgo && pipewire

package computer

import (
	"fmt"
	"image"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/jezek/xgb/xproto"
)

// The sign of a running call on the GNOME of scripts/qa/wayland-rc32, with
// Xwayland. That it stays above the programs is in internal/tools, see
// TestWaylandNativeBadgeStaysAbove.
func (s *badgeStage) sign(mode ControlMode) *waylandBadge {
	s.t.Helper()
	if os.Getenv("DISPLAY") == "" {
		s.t.Skip("this GNOME runs without Xwayland")
	}
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		s.t.Fatal(err)
	}
	begin := time.Now()
	l, err := openWaylandBadge(s.t.Context(), bus, ControlIndicatorRequest{Mode: mode})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Logf("shown after %s", time.Since(begin).Round(time.Millisecond))
	s.t.Cleanup(func() { _ = l.Close() })
	return l
}

// signs are the windows of the sign that the X server knows.
func signs(t *testing.T, x *xClient) (ids []xproto.Window) {
	t.Helper()
	tree, err := xproto.QueryTree(x.conn, x.root).Reply()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range tree.Children {
		class, err := xproto.GetProperty(x.conn, false, id, xproto.AtomWmClass, xproto.AtomString, 0, 64).Reply()
		if err != nil || !strings.HasPrefix(string(class.Value), badgeAppID) {
			continue
		}
		if a, err := xproto.GetWindowAttributes(x.conn, id).Reply(); err == nil && a.OverrideRedirect && a.MapState == xproto.MapStateViewable {
			ids = append(ids, id)
		}
	}
	return ids
}

func testX(t *testing.T) *xClient {
	t.Helper()
	x, err := dialX(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_ = x.wire.SetDeadline(time.Time{})
	t.Cleanup(x.close)
	return x
}

func (s *badgeStage) desktop() image.Rectangle {
	px := func(n int) int { return int(float64(n) * s.scale) }
	return image.Rect(0, px(s.area.Min.Y), px(s.area.Max.X), px(s.area.Max.Y))
}

func TestWaylandNativeSignPointer(t *testing.T) {
	s := newBadgeStage(t)
	before := s.look("sign-before")
	l := s.sign(ControlControlling)
	x := testX(t)
	if n := len(signs(t, x)); n != 1 {
		t.Fatalf("%d signs", n)
	}
	s.look("sign")
	stop := stopButton(BadgePrompt{})
	s.to(BadgePrompt{}, stop)
	s.look("sign-hover")
	// The input of the AI goes through, wherever it is.
	if err := l.LetThrough(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	s.click()
	if signalledStop(l.Stopped()) {
		t.Fatal("a click that goes through pressed Stop")
	}
	if err := l.LetThrough(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	// Beside the visible part nothing happens, and the person can move it.
	s.to(BadgePrompt{}, image.Pt(4, 4))
	s.click()
	s.to(BadgePrompt{}, image.Pt(60, 60))
	s.button(true)
	for range 20 {
		s.call("NotifyPointerMotionRelative", 10.0, 6.0)
		time.Sleep(25 * time.Millisecond)
	}
	s.button(false)
	s.look("sign-dragged")
	if signalledStop(l.Stopped()) {
		t.Fatal("moving the sign pressed Stop")
	}
	to := stop.Sub(image.Pt(60, 60))
	s.call("NotifyPointerMotionRelative", float64(to.X), float64(to.Y))
	time.Sleep(150 * time.Millisecond)
	s.click()
	if !signalledStop(l.Stopped()) {
		t.Fatal("Stop did nothing after moving the sign")
	}
	s.endPointer()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if n := len(signs(t, x)); n != 0 {
		t.Fatalf("%d signs are left", n)
	}
	if !samePixels(before, s.look("sign-after"), s.desktop()) {
		t.Fatal("something of the sign is left on the desktop")
	}
}

// The pointer rests on the sign or beside it while the sign lets go of its place
// and takes it again. Every click must land where it belongs. To move the pointer
// away in between would hide the fault of Mutter 46, see settle.
func TestWaylandNativeSignLetsThroughAtOnce(t *testing.T) {
	s := newBadgeStage(t)
	stop := stopButton(BadgePrompt{})
	for i := range 12 {
		l := s.sign(ControlControlling)
		s.to(BadgePrompt{}, stop.Add(image.Pt(0, 90*(i%2)))) // on Stop, or below the sign
		for range 4 {
			if err := l.LetThrough(t.Context(), true); err != nil {
				t.Fatal(err)
			}
			if i%2 == 1 {
				s.call("NotifyPointerMotionRelative", 0.0, -90.0)
			}
			s.click()
			if signalledStop(l.Stopped()) {
				t.Fatalf("round %d: a click that goes through pressed Stop", i)
			}
			if i%2 == 1 {
				s.call("NotifyPointerMotionRelative", 0.0, 90.0)
			}
			if err := l.LetThrough(t.Context(), false); err != nil {
				t.Fatal(err)
			}
		}
		if i%2 == 1 {
			s.call("NotifyPointerMotionRelative", 0.0, -90.0)
		}
		s.click()
		if !signalledStop(l.Stopped()) {
			t.Errorf("round %d: Stop missed the click", i)
		}
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
	}
	s.endPointer()
}

// What a picture would show right after Conceal, many times.
func TestWaylandNativeSignIsInNoPicture(t *testing.T) {
	s := newBadgeStage(t)
	before := s.look("")
	l := s.sign(ControlObserving)
	time.Sleep(700 * time.Millisecond)
	if samePixels(before, s.look(""), s.desktop()) {
		t.Fatal("no sign on the screen")
	}
	call := WithPortalInput(t.Context())
	var took []time.Duration
	seen := 0
	for i := range 60 {
		// Also while it changes its words.
		if err := l.Present(call, []ControlMode{ControlStandby, ControlObserving}[i%2]); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(i%7) * 9 * time.Millisecond)
		begin := time.Now()
		if err := l.Conceal(t.Context()); err != nil {
			t.Fatal(err)
		}
		took = append(took, time.Since(begin))
		im, err := nativePipeWire(t, s.node, 8*time.Second)
		if err == nil && !samePixels(before, im, s.desktop()) {
			seen++
			t.Errorf("round %d: the sign is in the picture", i)
		}
		l.Reveal()
		time.Sleep(20 * time.Millisecond)
	}
	slices.Sort(took)
	t.Logf("%d of 60 pictures with the sign; gone after %s in the middle, %s at most", seen, took[30].Round(time.Millisecond), took[59].Round(time.Millisecond))
	time.Sleep(200 * time.Millisecond)
	if samePixels(before, s.look(""), s.desktop()) {
		t.Fatal("the sign did not come back")
	}
	if signalledStop(l.Stopped()) {
		t.Fatal("Stop was pressed")
	}
}

// The sign is on each display: nobody has to look for it.
func TestWaylandNativeSignSecondDisplay(t *testing.T) {
	s := newBadgeStage(t)
	before := s.look("sign-second-before")
	s.sign(ControlControlling)
	x := testX(t)
	if n := len(signs(t, x)); n != 2 {
		t.Fatalf("%d signs on two displays", n)
	}
	time.Sleep(500 * time.Millisecond)
	if samePixels(before, s.look("sign-second"), image.Rect(510, 0, 770, 250)) {
		t.Fatal("no sign on the second display")
	}
}

// The display gets another size and another scale while a call runs.
func TestWaylandNativeSignFollowsTheDisplay(t *testing.T) {
	s := newBadgeStage(t)
	l := s.sign(ControlControlling)
	x := testX(t)
	place := func() (r image.Rectangle) {
		t.Helper()
		ids := signs(t, x)
		if len(ids) != 1 {
			t.Fatalf("%d signs", len(ids))
		}
		g, err := xproto.GetGeometry(x.conn, xproto.Drawable(ids[0])).Reply()
		if err != nil {
			t.Fatal(err)
		}
		return image.Rect(int(g.X), int(g.Y), int(g.X)+int(g.Width), int(g.Y)+int(g.Height))
	}
	before := place()
	const name = "org.gnome.Mutter.DisplayConfig"
	desk, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer desk.Close()
	type spec struct{ Connector, Vendor, Product, Serial string }
	var serial uint32
	var monitors []struct {
		Spec  spec
		Modes []struct {
			ID            string
			Width, Height int32
			Refresh, Best float64
			Scales        []float64
			Properties    map[string]dbus.Variant
		}
		Properties map[string]dbus.Variant
	}
	state := desk.Object(name, "/org/gnome/Mutter/DisplayConfig").Call(name+".GetCurrentState", 0)
	if state.Err != nil {
		t.Fatal(state.Err)
	}
	if err := dbus.Store(state.Body[:2], &serial, &monitors); err != nil {
		t.Fatal(err)
	}
	type monitor struct {
		Connector, Mode string
		Properties      map[string]dbus.Variant
	}
	type area struct {
		X, Y      int32
		Scale     float64
		Transform uint32
		Primary   bool
		Monitors  []monitor
	}
	apply := func(mode uint32, scale float64) {
		t.Helper()
		config := []area{{Scale: scale, Primary: true, Monitors: []monitor{{monitors[0].Spec.Connector, monitors[0].Modes[0].ID, map[string]dbus.Variant{}}}}}
		if err := desk.Object(name, "/org/gnome/Mutter/DisplayConfig").Call(name+".ApplyMonitorsConfig", 0, serial, uint32(1), config,
			map[string]dbus.Variant{"layout-mode": dbus.MakeVariant(mode)}).Err; err != nil {
			t.Fatal(err)
		}
		if err := dbus.Store(desk.Object(name, "/org/gnome/Mutter/DisplayConfig").Call(name+".GetCurrentState", 0).Body[:1], &serial); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1800 * time.Millisecond)
	}
	for _, step := range []struct {
		mode  uint32
		scale float64
		times int
	}{{1, 2, 1}, {2, 2, 2}, {2, 1, 1}} {
		apply(step.mode, step.scale)
		got := place()
		t.Logf("layout mode %d, scale %v: %v", step.mode, step.scale, got)
		if got.Dx() != before.Dx()*step.times || got.Dy() != before.Dy()*step.times {
			t.Errorf("the sign is %v, it was %v", got, before)
		}
	}
	if got := place(); got != before {
		t.Errorf("the sign did not return: %v, it was %v", got, before)
	}
	if err := l.LetThrough(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if l.over() || signalledStop(l.Stopped()) {
		t.Fatal("the sign ended")
	}
}

// Another program can end the X11 connection, and Xwayland can end. Then the
// call goes on with the ordinary window, and the next one tries again.
func TestWaylandNativeSignFallsBack(t *testing.T) {
	s := newBadgeStage(t)
	before := s.look("")
	l := s.sign(ControlControlling)
	x := testX(t)
	ids := signs(t, x)
	if len(ids) != 1 {
		t.Fatalf("%d signs", len(ids))
	}
	if err := xproto.KillClientChecked(x.conn, uint32(ids[0])).Check(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	if signalledStop(l.Stopped()) || l.over() {
		t.Fatal("the call ended with the sign")
	}
	if n := len(signs(t, x)); n != 0 {
		t.Fatalf("%d signs", n)
	}
	if samePixels(before, s.look("sign-fallback"), s.desktop()) {
		t.Fatal("no badge at all")
	}
	if err := l.Conceal(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !samePixels(before, s.look(""), s.desktop()) {
		t.Fatal("the ordinary window is in the picture")
	}
	l.Reveal()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	s.sign(ControlControlling)
	if n := len(signs(t, x)); n != 1 {
		t.Fatalf("%d signs after the fallback", n)
	}
}

// A long call: the connection stays, and nothing piles up.
func TestWaylandNativeSignLasts(t *testing.T) {
	s := newBadgeStage(t)
	l := s.sign(ControlControlling)
	x := testX(t)
	first := signs(t, x)
	end := time.Now().Add(20 * time.Second)
	for i := 0; time.Now().Before(end); i++ {
		if err := l.LetThrough(t.Context(), i%2 == 0); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Millisecond)
	}
	if l.over() || signalledStop(l.Stopped()) {
		t.Fatal("the sign ended by itself")
	}
	if got := signs(t, x); fmt.Sprint(got) != fmt.Sprint(first) {
		t.Fatalf("the sign was opened again: %v %v", first, got)
	}
}

// GNOME hides all windows in its Overview. A call that starts there works, and
// its sign is on top as soon as the Overview closes.
func TestWaylandNativeSignInTheOverview(t *testing.T) {
	s := newBadgeStage(t)
	desk, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer desk.Close()
	overview := func(open bool) {
		t.Helper()
		if err := desk.Object("org.gnome.Shell", "/org/gnome/Shell").SetProperty("org.gnome.Shell.OverviewActive", dbus.MakeVariant(open)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1500 * time.Millisecond)
	}
	before := s.look("")
	overview(true)
	defer overview(false)
	begin := time.Now()
	l := s.sign(ControlControlling)
	if took := time.Since(begin); took > 1500*time.Millisecond {
		t.Errorf("the sign took %s", took)
	}
	x := testX(t)
	if n := len(signs(t, x)); n != 1 {
		t.Fatalf("%d signs", n)
	}
	s.look("sign-overview")
	begin = time.Now()
	if err := l.Conceal(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Logf("concealed in %s", time.Since(begin).Round(time.Millisecond))
	overview(false)
	if !samePixels(before, s.look(""), s.desktop()) {
		t.Error("the hidden sign came back with the windows")
	}
	l.Reveal()
	time.Sleep(200 * time.Millisecond)
	if samePixels(before, s.look("sign-after-overview"), s.desktop()) {
		t.Fatal("no sign after the Overview")
	}
	if l.over() || signalledStop(l.Stopped()) {
		t.Fatal("the sign ended")
	}
}
