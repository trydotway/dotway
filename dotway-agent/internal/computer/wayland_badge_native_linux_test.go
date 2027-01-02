//go:build linux && !android && cgo && pipewire

package computer

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// The badge tests run on the throwaway GNOME of scripts/qa/wayland-rc32 with
// synthetic questions and a synthetic background. Mutter's own interface moves
// the pointer there. A real person at a real mouse is a separate acceptance.
type badgeStage struct {
	t       *testing.T
	dir     string
	node    uint32
	scale   float64 // of the display
	area    image.Rectangle
	pointer dbus.BusObject
	path    dbus.ObjectPath
	desk    *dbus.Conn
	mode    ControlMode
	title   string
}

func newBadgeStage(t *testing.T) *badgeStage {
	t.Helper()
	dir := os.Getenv("DOTWAY_WAYLAND_TEST_BADGE_DIR")
	if dir == "" {
		t.Skip("set DOTWAY_WAYLAND_TEST_BADGE_DIR in the throwaway GNOME")
	}
	s := &badgeStage{t: t, dir: dir, node: nativeNode(t, "DOTWAY_PIPEWIRE_TEST_MONITOR_NODE"), scale: 1,
		mode: ControlObserving, title: "Waiting for you"}
	if v, err := strconv.ParseFloat(os.Getenv("DOTWAY_WAYLAND_TEST_SCALE"), 64); err == nil {
		s.scale = v
	}
	var w, h, top int
	if _, err := fmt.Sscanf(os.Getenv("DOTWAY_WAYLAND_TEST_AREA"), "%dx%d+%d", &w, &h, &top); err != nil {
		t.Fatal("DOTWAY_WAYLAND_TEST_AREA: ", err)
	}
	s.area = image.Rect(0, top, w, h) // logical, below the panel
	return s
}

func (s *badgeStage) question(p BadgePrompt, timeout time.Duration) (*waylandBadge, *PromptDecision) {
	s.t.Helper()
	d, err := NewPromptDecision(p, time.Now().Add(timeout))
	if err != nil {
		s.t.Fatal(err)
	}
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		s.t.Fatal(err)
	}
	vi := &atomic.Bool{}
	vi.Store(os.Getenv("DOTWAY_WAYLAND_TEST_LANG") != "en")
	begin := time.Now()
	l, err := openWaylandBadge(s.t.Context(), bus, ControlIndicatorRequest{Mode: s.mode, TaskTitle: s.title, Prompt: d, Vietnamese: vi})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Logf("shown after %s, reduced motion %v", time.Since(begin).Round(time.Millisecond), l.reduced)
	s.t.Cleanup(func() { _ = l.Close() })
	return l, d
}

func (s *badgeStage) look(name string) *image.RGBA {
	s.t.Helper()
	// This recording lives on between two looks, other than the one of a
	// screen_capture. Its first frame can be the last one of the look before,
	// and PipeWire sometimes hands a reader that comes back a buffer without
	// memory.
	read := func() *image.RGBA {
		for try := 0; ; try++ {
			img, err := nativePipeWire(s.t, s.node, 8*time.Second)
			if err == nil {
				return img
			}
			if try == 3 || !strings.Contains(err.Error(), "unmapped screen buffer") {
				s.t.Fatal(err)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	read()
	time.Sleep(20 * time.Millisecond)
	img := read()
	if name != "" {
		file, err := os.Create(filepath.Join(s.dir, name+".png"))
		if err != nil {
			s.t.Fatal(err)
		}
		defer file.Close()
		if err := png.Encode(file, img); err != nil {
			s.t.Fatal(err)
		}
	}
	return img
}

func (s *badgeStage) call(method string, args ...any) {
	s.t.Helper()
	const name = "org.gnome.Mutter.RemoteDesktop"
	if s.desk == nil {
		desk, err := dbus.ConnectSessionBus()
		if err != nil {
			s.t.Fatal(err)
		}
		s.desk = desk
		s.t.Cleanup(s.endPointer)
		if err := desk.Object(name, "/org/gnome/Mutter/RemoteDesktop").Call(name+".CreateSession", 0).Store(&s.path); err != nil {
			s.t.Fatal(err)
		}
		if err := desk.Object(name, s.path).Call(name+".Session.Start", 0).Err; err != nil {
			s.t.Fatal(err)
		}
		// The pointer is made by the first motion, which itself is lost.
		if err := desk.Object(name, s.path).Call(name+".Session.NotifyPointerMotionRelative", 0, 1.0, 1.0).Err; err != nil {
			s.t.Fatal(err)
		}
		time.Sleep(400 * time.Millisecond)
	}
	if err := s.desk.Object(name, s.path).Call(name+".Session."+method, 0, args...).Err; err != nil {
		s.t.Fatal(err)
	}
}

func (s *badgeStage) endPointer() {
	if s.desk != nil {
		_ = s.desk.Close()
		s.desk = nil
		time.Sleep(200 * time.Millisecond)
	}
}

// to moves the pointer to a place on the badge, in the badge's own 96 dpi units.
func (s *badgeStage) to(p BadgePrompt, at image.Point) {
	s.t.Helper()
	b, err := newBadge(96)
	if err != nil {
		s.t.Fatal(err)
	}
	g, ok := goldenPromptLayout(s.area, 96, p, b)
	if len(p.Options) == 0 {
		g, ok = goldenLayoutFor(s.area, 96)
	}
	if !ok {
		s.t.Fatal("no layout")
	}
	target := g.chip.Min.Add(at)
	// Start in the bottom right corner: the top left one opens the Overview.
	s.call("NotifyPointerMotionRelative", 9000.0, 9000.0)
	s.call("NotifyPointerMotionRelative", float64(target.X-s.area.Max.X+1), float64(target.Y-s.area.Max.Y+1))
	time.Sleep(150 * time.Millisecond)
}

func (s *badgeStage) button(down bool) {
	s.t.Helper()
	s.call("NotifyPointerButton", int32(0x110), down)
	time.Sleep(60 * time.Millisecond)
}

func (s *badgeStage) click() { s.button(true); s.button(false) }

func row(p BadgePrompt, i int) image.Point {
	b, _ := newBadge(96)
	g, _ := goldenPromptLayout(image.Rect(0, 0, 1920, 1080), 96, p, b)
	r := goldenPromptRow(g, 96, i, len(p.Options))
	return r.Min.Add(r.Size().Div(2))
}

func cross(p BadgePrompt) image.Point {
	b, _ := newBadge(96)
	g, _ := goldenPromptLayout(image.Rect(0, 0, 1920, 1080), 96, p, b)
	r := goldenPromptCancel(g, 96)
	return r.Min.Add(r.Size().Div(2))
}

func stopButton(p BadgePrompt) image.Point {
	if len(p.Options) == 0 {
		return image.Pt(168, 60)
	}
	return image.Pt(168+(260-188)/2, 60)
}

func askAI() BadgePrompt {
	return BadgePrompt{Question: "Bạn muốn kết nối AI nào?", Options: []PromptOption{
		{ID: "chatgpt", Label: "ChatGPT", Icon: "brand-openai"}, {ID: "claude", Label: "Claude", Icon: "brand-claude"}, {ID: "other", Label: "AI khác", Icon: "plug"}}}
}

func answered(t *testing.T, d *PromptDecision, limit time.Duration) PromptResponse {
	t.Helper()
	select {
	case <-d.Done():
	case <-time.After(limit):
	}
	r, _ := d.Result()
	return r
}

func allowTestClicks(t *testing.T) {
	previous := waylandInputOrigin
	waylandInputOrigin = func(*localInputGuard) inputOrigin { return inputLocal }
	t.Cleanup(func() { waylandInputOrigin = previous })
}

func TestWaylandNativeBadgeAnswer(t *testing.T) {
	s := newBadgeStage(t)
	allowTestClicks(t)
	before := s.look("before")
	p := askAI()
	l, d := s.question(p, time.Minute)
	for i := range 6 {
		s.look(fmt.Sprintf("opening-%d", i))
	}
	time.Sleep(1200 * time.Millisecond)
	s.look("question")
	s.to(p, row(p, 1))
	s.look("hover")
	s.click()
	if r := answered(t, d, time.Second); r.Status != PromptSelected || r.OptionID != "claude" {
		t.Fatalf("answer=%+v", r)
	}
	if err := l.CollapsePrompt(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		s.look(fmt.Sprintf("closing-%d", i))
	}
	time.Sleep(700 * time.Millisecond)
	s.look("waiting")
	if l.over() {
		t.Fatal("the waiting badge ended by itself")
	}
	if err := l.Present(t.Context(), ControlStandby); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []ControlMode{ControlObserving, ControlControlling} {
		if l.Present(t.Context(), mode) == nil {
			t.Fatalf("the question badge stood for %q", mode)
		}
	}
	s.endPointer()
	begin := time.Now()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	after := s.look("after")
	t.Logf("closed in %s", time.Since(begin).Round(time.Millisecond))
	// The clock in the panel may change: compare the area of the badge only.
	area := image.Rect(int(float64(s.area.Min.X)*s.scale), int(float64(s.area.Min.Y)*s.scale), int(float64(s.area.Max.X)*s.scale), int(float64(s.area.Max.Y)*s.scale))
	if !samePixels(before, after, area) {
		t.Fatal("something of the badge is left on the desktop")
	}
}

func samePixels(a, b *image.RGBA, area image.Rectangle) bool {
	crop := func(im *image.RGBA) []byte {
		out := image.NewRGBA(image.Rectangle{Max: area.Size()})
		draw.Draw(out, out.Rect, im, area.Min, draw.Src)
		return out.Pix
	}
	return a.Rect == b.Rect && bytes.Equal(crop(a), crop(b))
}

// Without any injecting session the real guard accepts, again and again: a
// person's own click must count on this desktop.
func TestWaylandNativeBadgeAcceptsLocalClicks(t *testing.T) {
	newBadgeStage(t)
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	g, err := newLocalInputGuard(t.Context(), bus)
	if err != nil {
		t.Fatal(err)
	}
	for range 10 {
		time.Sleep(100 * time.Millisecond)
		if g.look() != inputLocal {
			t.Fatal("a local click would be refused")
		}
	}
}

func TestWaylandNativeBadgeRefusesInjectedClicks(t *testing.T) {
	s := newBadgeStage(t)
	p := askAI()
	_, d := s.question(p, time.Minute)
	time.Sleep(700 * time.Millisecond)
	s.to(p, row(p, 0))
	s.click()
	if r := answered(t, d, 500*time.Millisecond); r.Status != "" {
		t.Fatalf("an injected click answered: %+v", r)
	}
	// The injecting session is over, but its click could still be on its way.
	s.endPointer()
	s.to(p, row(p, 0))
	s.click()
	if r := answered(t, d, 500*time.Millisecond); r.Status != "" {
		t.Fatalf("an injected click answered: %+v", r)
	}
	// Dismissing is never an approval, so it stays possible.
	s.to(p, cross(p))
	s.click()
	if r := answered(t, d, time.Second); r.Status != PromptDeclined || r.OptionID != "" {
		t.Fatalf("X gave %+v", r)
	}
	s.endPointer()
}

// GNOME keeps a session of its Remote Desktop dialog when the person cancels it.
// Dotway ends it, says meanwhile why no choice counts, and then takes one.
func TestWaylandNativeBadgeAfterALeftover(t *testing.T) {
	s := newBadgeStage(t)
	const name = "org.gnome.Mutter.RemoteDesktop"
	portal, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer portal.Close()
	var left dbus.ObjectPath
	if err := portal.Object(name, "/org/gnome/Mutter/RemoteDesktop").Call(name+".CreateSession", 0).Store(&left); err != nil {
		t.Fatal(err)
	}
	look, clicks := waylandInputOrigin, atomic.Bool{}
	var since, last atomic.Int64
	last.Store(-1)
	waylandInputOrigin = func(g *localInputGuard) inputOrigin {
		origin := look(g)
		if int64(origin) != last.Swap(int64(origin)) {
			since.Store(time.Now().UnixMilli())
			t.Logf("reason %d", origin)
		}
		if clicks.Load() { // the click of this test comes from a session itself
			return inputLocal
		}
		return origin
	}
	// The badge's cleanup must have stopped its watcher before restoring this hook.
	t.Cleanup(func() { waylandInputOrigin = look })
	p := askAI()
	begin := time.Now()
	_, d := s.question(p, time.Minute)
	time.Sleep(2 * time.Second)
	s.look("leftover")
	for last.Load() != int64(inputLocal) && time.Since(begin) < 10*time.Second {
		time.Sleep(20 * time.Millisecond)
	}
	if last.Load() != int64(inputLocal) {
		t.Fatal("the leftover still blocks every choice")
	}
	t.Logf("cleared %s after the question", time.UnixMilli(since.Load()).Sub(begin).Round(100*time.Millisecond))
	if open, err := mutterSessions(t.Context(), portal); err != nil || len(open) != 0 {
		t.Fatalf("%v %v", open, err)
	}
	time.Sleep(2500 * time.Millisecond)
	s.look("leftover-gone")
	clicks.Store(true)
	time.Sleep(1100 * time.Millisecond)
	s.to(p, row(p, 1))
	s.click()
	if r := answered(t, d, time.Second); r.Status != PromptSelected || r.OptionID != "claude" {
		t.Fatalf("answer=%+v", r)
	}
	s.endPointer()
	if err := portal.BusObject().Call("org.freedesktop.DBus.Peer.Ping", 0).Err; err != nil {
		t.Fatal(err)
	}
}

// While a program controls the desktop the card says so.
func TestWaylandNativeBadgeSaysWhy(t *testing.T) {
	s := newBadgeStage(t)
	p := askAI()
	_, d := s.question(p, time.Minute)
	time.Sleep(700 * time.Millisecond)
	s.to(p, row(p, 0))
	s.click()
	time.Sleep(time.Second)
	s.look("says-why")
	s.endPointer()
	time.Sleep(3 * time.Second)
	s.look("says-why-over")
	if r, done := d.Result(); done {
		t.Fatalf("%+v", r)
	}
}

func TestWaylandNativeBadgeStop(t *testing.T) {
	s := newBadgeStage(t)
	p := askAI()
	l, d := s.question(p, time.Minute)
	time.Sleep(700 * time.Millisecond)
	s.to(p, stopButton(p))
	s.look("stop-hover")
	s.click()
	select {
	case <-l.Stopped():
	case <-time.After(time.Second):
		t.Fatal("Stop did nothing")
	}
	if r, ok := d.Result(); ok && r.Status == PromptSelected {
		t.Fatal("Stop answered the question")
	}
	s.endPointer()
}

// Clicks beside the visible badge, and a press that moves away, do nothing.
func TestWaylandNativeBadgeMisses(t *testing.T) {
	s := newBadgeStage(t)
	allowTestClicks(t)
	p := askAI()
	_, d := s.question(p, time.Minute)
	s.to(p, row(p, 0))
	s.click() // still opening on a slow machine, or beside: see below
	time.Sleep(700 * time.Millisecond)
	if r, ok := d.Result(); ok {
		t.Logf("already open when clicked: %+v", r)
		return
	}
	s.to(p, row(p, 0))
	s.button(true)
	s.to(p, row(p, 2))
	s.button(false)
	s.to(p, image.Pt(130, 260))
	s.click()
	if r := answered(t, d, 300*time.Millisecond); r.Status != "" {
		t.Fatalf("a missed click answered: %+v", r)
	}
	s.endPointer()
}

func TestWaylandNativeBadgeDrag(t *testing.T) {
	s := newBadgeStage(t)
	allowTestClicks(t)
	p := askAI()
	_, d := s.question(p, time.Minute)
	time.Sleep(1200 * time.Millisecond)
	s.to(p, image.Pt(60, 60))
	s.button(true)
	for range 20 {
		s.call("NotifyPointerMotionRelative", 10.0, 6.0)
		time.Sleep(25 * time.Millisecond)
	}
	s.button(false)
	s.look("dragged")
	b, _ := newBadge(96)
	g, _ := goldenPromptLayout(image.Rect(0, 0, 1920, 1080), 96, p, b)
	r := goldenPromptRow(g, 96, 2, 3)
	to := r.Min.Add(r.Size().Div(2)).Sub(image.Pt(60, 60))
	s.call("NotifyPointerMotionRelative", float64(to.X), float64(to.Y))
	time.Sleep(150 * time.Millisecond)
	s.click()
	if r := answered(t, d, time.Second); r.OptionID != "other" {
		t.Fatalf("after moving the badge: %+v", r)
	}
	s.endPointer()
}

func TestWaylandNativeBadgeCancelledRequest(t *testing.T) {
	newBadgeStage(t)
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	d, _ := NewPromptDecision(askAI(), time.Now().Add(time.Minute))
	// A timer races fast compositors and used to skip the assertion.
	cancel()
	l, err := openWaylandBadge(ctx, bus, ControlIndicatorRequest{Mode: ControlObserving, Prompt: d})
	if err == nil {
		_ = l.Close()
		t.Fatal("a cancelled request showed a badge")
	}
	if bus.Connected() {
		t.Fatal("the bus connection of a cancelled question is still open")
	}
}

func TestWaylandNativeBadgeCancelledWhileOpening(t *testing.T) {
	newBadgeStage(t)
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Cancel at the first origin check inside window.open, before the
	// window can signal ready. No timer, and keep the real input guard.
	previous := waylandInputOrigin
	t.Cleanup(func() { waylandInputOrigin = previous })
	waylandInputOrigin = func(g *localInputGuard) inputOrigin {
		origin := previous(g)
		cancel()
		return origin
	}
	d, err := NewPromptDecision(askAI(), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	l, err := openWaylandBadge(ctx, bus, ControlIndicatorRequest{Mode: ControlObserving, Prompt: d})
	if l != nil {
		_ = l.Close()
		t.Fatal("cancelled badge was returned as ready")
	}
	if err != context.Canceled || bus.Connected() {
		t.Fatalf("opening was not cancelled cleanly, err=%v connected=%v", err, bus.Connected())
	}
}

// TestWaylandNativeBadgePicture stores the badge at rest for the comparison
// with the pictures of Windows.
func TestWaylandNativeBadgePicture(t *testing.T) {
	s := newBadgeStage(t)
	f := parityFrames[0]
	if os.Getenv("DOTWAY_WAYLAND_TEST_LANG") == "en" {
		f = parityFrames[2]
	}
	begin := time.Now()
	l, d := s.question(f.prompt, time.Minute)
	if l.reduced {
		// No motion at all: complete with the first picture.
		first := s.look("")
		time.Sleep(time.Second)
		if !samePixels(first, s.look(""), image.Rect(0, 60, first.Rect.Dx(), first.Rect.Dy())) {
			t.Fatal("the badge moves although motion is reduced")
		}
	}
	time.Sleep(time.Until(begin.Add(2 * time.Second)))
	s.look(f.name)
	s.to(f.prompt, row(f.prompt, 1))
	s.look(f.name + "-hover")
	s.to(f.prompt, stopButton(f.prompt))
	s.look(f.name + "-stop")
	d.SelectLocal(0)
	if err := l.CollapsePrompt(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	s.to(BadgePrompt{}, image.Pt(94, 200))
	s.look("waiting")
	s.endPointer()
}

// The badge appears on the display that the person is using.
func TestWaylandNativeBadgeSecondDisplay(t *testing.T) {
	s := newBadgeStage(t)
	// One long jump stops at the edge of the first display.
	s.call("NotifyPointerMotionRelative", 9000.0, 9000.0)
	s.call("NotifyPointerMotionRelative", -300.0, -300.0)
	for range 20 {
		s.call("NotifyPointerMotionRelative", 50.0, 0.0)
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	before := s.look("second-before")
	s.question(askAI(), time.Minute)
	time.Sleep(1200 * time.Millisecond)
	after := s.look("second-question")
	if samePixels(before, after, image.Rect(510, 0, 770, 250)) {
		t.Fatal("no badge on the display with the pointer")
	}
	s.endPointer()
}

// Every move of the pointer lights exactly the row below it.
func TestWaylandNativeBadgeHoverFollows(t *testing.T) {
	s := newBadgeStage(t)
	// Exercise the local, fixed-layout card. Our synthetic pointer otherwise
	// triggers the remote-control warning and moves the rows mid-measurement.
	// RefusesInjectedClicks and SaysWhy exercise the actual guard separately.
	allowTestClicks(t)
	p := askAI()
	s.question(p, time.Minute)
	time.Sleep(1300 * time.Millisecond)
	b, _ := newBadge(96)
	g, _ := goldenPromptLayout(s.area, 96, p, b)
	rest := s.look("")
	lit := func(im *image.RGBA) (rows []int) {
		for i := range p.Options {
			r := goldenPromptRow(g, 96, i, len(p.Options))
			at := g.chip.Min.Add(image.Pt(r.Max.X-20, r.Min.Y+13)) // right of the text
			x, y := int(float64(at.X)*s.scale), int(float64(at.Y)*s.scale)
			if a, b := im.RGBAAt(x, y), rest.RGBAAt(x, y); a != b {
				rows = append(rows, i)
			}
		}
		return rows
	}
	for i := range 15 {
		want := (i * 2) % 3
		s.to(p, row(p, want))
		var got []int
		looks := 0
		for looks < 8 {
			looks++
			if got = lit(s.look("")); len(got) == 1 && got[0] == want {
				break
			}
		}
		if len(got) != 1 || got[0] != want {
			t.Fatalf("move %d: rows %v are lit, want %d", i, got, want)
		}
		if looks > 1 {
			t.Logf("move %d: seen at look %d", i, looks)
		}
	}
	s.endPointer()
}

// The request for the screen: explain, wait beside the dialog of GNOME, tell the
// result. Then a badge that is never in a picture.
func TestWaylandNativeBadgePermission(t *testing.T) {
	s := newBadgeStage(t)
	s.mode, s.title = ControlStandby, "" // nothing is observed yet
	allowTestClicks(t)
	before := s.look("before")
	ask := BadgePrompt{Question: "Cho phép AI xem màn hình?", Icon: "device-desktop", Options: []PromptOption{
		{ID: "allow", Label: "Cấp quyền", Icon: "shield-check"}, {ID: "later", Label: "Để sau", Icon: "clock"},
	}}.WithNote("GNOME sẽ mở hộp Share Screen. Bạn chọn màn hình, giữ dấu “Remember this selection” rồi bấm Share. Quyền được nhớ tới khi bạn thu hồi.")
	l, d := s.question(ask, time.Minute)
	time.Sleep(1300 * time.Millisecond)
	s.look("permission-ask")
	card := func(p BadgePrompt) *PromptDecision {
		next, err := NewPromptDecision(p, time.Now().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	waiting := card(LocalNotice("Đang chờ bạn bấm Share", "clock", "Trong hộp Share Screen: chọn màn hình, giữ dấu “Remember this selection”, bấm Share. Dotway chưa có quyền cho tới lúc đó."))
	if l.ShowCard(t.Context(), waiting, true) == nil {
		t.Fatal("an open question was replaced")
	}
	s.to(ask, row(ask, 0))
	s.click()
	if r := answered(t, d, time.Second); r.OptionID != "allow" {
		t.Fatalf("answer=%+v", r)
	}
	if err := l.ShowCard(t.Context(), waiting, true); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1300 * time.Millisecond)
	aside := s.look("permission-waiting")
	px := func(n int) int { return int(float64(n) * s.scale) }
	middle := image.Rect(px(s.area.Max.X/2-270), px(s.area.Min.Y), px(s.area.Max.X/2+270), px(s.area.Max.Y))
	if !samePixels(before, aside, middle) {
		t.Fatal("the waiting card covers the place of the dialog")
	}
	waiting.DeclineLocal()
	if err := l.ShowCard(t.Context(), card(LocalNotice("AI đã được xem màn hình", "shield-check", "GNOME đã nhớ lựa chọn. Thu hồi bằng nút Stop, hoặc tắt Computer Use trong Dotway.")), false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1300 * time.Millisecond)
	s.look("permission-granted")
	s.endPointer()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	sign, err := openWaylandBadge(t.Context(), bus, ControlIndicatorRequest{Mode: ControlObserving})
	if err != nil {
		t.Fatal(err)
	}
	defer sign.Close()
	time.Sleep(1200 * time.Millisecond)
	desktop := image.Rect(0, px(s.area.Min.Y), px(s.area.Max.X), px(s.area.Max.Y))
	for i := range 5 {
		if samePixels(before, s.look(fmt.Sprintf("observing-%d", i)), desktop) {
			t.Fatalf("round %d: no badge on the screen", i)
		}
		begin := time.Now()
		if err := sign.Conceal(t.Context()); err != nil {
			t.Fatal(err)
		}
		took := time.Since(begin)
		// One look, as screen_capture does it: no second frame may be needed.
		im, err := nativePipeWire(t, s.node, 8*time.Second)
		if err != nil && strings.Contains(err.Error(), "unmapped screen buffer") {
			im = s.look("")
		} else if err != nil {
			t.Fatal(err)
		}
		if !samePixels(before, im, desktop) {
			t.Errorf("round %d: the badge is in the picture", i)
		}
		t.Logf("gone after %s", took.Round(time.Millisecond))
		sign.Reveal()
		time.Sleep(300 * time.Millisecond)
	}
	if signalledStop(sign.Stopped()) {
		t.Fatal("concealing counted as Stop")
	}
}
