//go:build linux && !android && cgo && pipewire

package computer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
)

func TestWaylandMessageEncoding(t *testing.T) {
	got, err := wlMessage(7, 3, uint32(9), -2, "abc", "abcd", wlFixed(1.5))
	if err != nil {
		t.Fatal(err)
	}
	var want []byte
	for _, v := range []uint32{7, 0, 9, 0xfffffffe, 4} {
		want = binary.NativeEndian.AppendUint32(want, v)
	}
	want = append(want, 'a', 'b', 'c', 0)
	want = binary.NativeEndian.AppendUint32(want, 5)
	want = append(want, 'a', 'b', 'c', 'd', 0, 0, 0, 0)
	want = binary.NativeEndian.AppendUint32(want, 384)
	binary.NativeEndian.PutUint32(want[4:], uint32(len(want))<<16|3)
	if !bytes.Equal(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
	if _, err := wlMessage(1, 0, 1.5); err == nil {
		t.Fatal("an unknown argument type was accepted")
	}
	a := wlArgs{b: got[8:]}
	if a.uint() != 9 || a.int() != -2 || a.string() != "abc" || a.string() != "abcd" || a.fixed() != 1.5 || a.bad {
		t.Fatalf("decoding failed: %+v", a)
	}
}

func TestWaylandArgumentsSurviveBrokenEvents(t *testing.T) {
	for _, b := range [][]byte{nil, {1, 2}, binary.NativeEndian.AppendUint32(nil, 1<<31), binary.NativeEndian.AppendUint32(nil, 40)} {
		a := wlArgs{b: b}
		if s := a.string(); s != "" || !a.bad {
			t.Fatalf("%v gave %q bad=%v", b, s, a.bad)
		}
	}
}

func TestBadgeRegionIsWhatIsVisible(t *testing.T) {
	for _, dpi := range []int{96, 144, 192} {
		im, err := parityFrames[0].paint(dpi)
		if err != nil {
			t.Fatal(err)
		}
		scale := dpi * 120 / 96
		covered := map[image.Point]bool{}
		for _, r := range badgeRegion(im, scale) {
			for y := r.Min.Y; y < r.Max.Y; y++ {
				for x := r.Min.X; x < r.Max.X; x++ {
					if covered[image.Pt(x, y)] {
						t.Fatalf("%d dpi: overlapping parts at %d,%d", dpi, x, y)
					}
					covered[image.Pt(x, y)] = true
				}
			}
		}
		// Beside the logo and between header and card clicks go through.
		for p, want := range map[image.Point]bool{{X: 5, Y: 5}: false, {X: 130, Y: 60}: true, {X: 130, Y: 150}: true, {X: 1, Y: 150}: false, {X: 20, Y: 82}: false} {
			if covered[p] != want {
				t.Errorf("%d dpi: %v takes clicks=%v", dpi, p, covered[p])
			}
		}
		if dpi == 96 {
			for y := range im.Rect.Dy() {
				for x := range im.Rect.Dx() {
					if covered[image.Pt(x, y)] != (im.RGBAAt(x, y).A != 0) {
						t.Fatalf("pixel %d,%d", x, y)
					}
				}
			}
		}
	}
}

// quietWindow has no compositor: requests are only queued.
func quietWindow(t *testing.T, scale int, age time.Duration) (*badgeWindow, *PromptDecision) {
	t.Helper()
	d, err := NewPromptDecision(askAIPrompt(), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	l := &waylandBadge{prompt: d, stop: make(chan struct{}), quit: make(chan struct{}), done: make(chan struct{})}
	w := &badgeWindow{l: l, c: &wlConn{}, scale: scale, mode: ControlObserving, prompt: d, hover: noChoice, choice: noChoice,
		canvas: image.Pt(1280, 688), maximized: true, over: true}
	if err := w.layout(); err != nil {
		t.Fatal(err)
	}
	w.freshCard()
	w.started = time.Now().Add(-age) // the fonts take their time under -race
	return w, d
}

func askAIPrompt() BadgePrompt { return parityFrames[0].prompt }

func (w *badgeWindow) rowCentre(i int) image.Point {
	r := goldenPromptRow(w.g, w.brush.dpi, i, 3)
	return r.Min.Add(r.Size().Div(2))
}

func setLocalClicks(t *testing.T, local bool) *int {
	t.Helper()
	asked, previous := 0, waylandInputOrigin
	waylandInputOrigin = func(*localInputGuard) inputOrigin {
		asked++
		if local {
			return inputLocal
		}
		return inputRemote
	}
	t.Cleanup(func() { waylandInputOrigin = previous })
	return &asked
}

func TestWaylandBadgeAnswerRules(t *testing.T) {
	click := func(w *badgeWindow, from, to image.Point) {
		w.press(from, from, 1)
		w.release(to)
	}
	for _, scale := range []int{120, 150, 180, 210, 240} {
		setLocalClicks(t, true)
		w, d := quietWindow(t, scale, time.Second)
		click(w, w.rowCentre(0), w.rowCentre(1))
		click(w, image.Pt(1, 200), w.rowCentre(1))
		if _, done := d.Result(); done {
			t.Fatal("a press that ended elsewhere answered")
		}
		click(w, w.rowCentre(2), w.rowCentre(2).Add(image.Pt(3, 2)))
		if r, _ := d.Result(); r.Status != PromptSelected || r.OptionID != "other" {
			t.Fatalf("scale %d: %+v", scale, r)
		}
	}

	// Injected input: no choice, but the question can be dismissed.
	setLocalClicks(t, false)
	w, d := quietWindow(t, 120, time.Second)
	click(w, w.rowCentre(0), w.rowCentre(0))
	if _, done := d.Result(); done {
		t.Fatal("an injected click answered")
	}
	w.steady = time.Time{}
	x := goldenPromptCancel(w.g, 96)
	click(w, x.Min.Add(image.Pt(9, 9)), x.Min.Add(image.Pt(9, 9)))
	if r, _ := d.Result(); r.Status != PromptDeclined {
		t.Fatalf("X gave %+v", r)
	}

	// Not while the card still opens, unless motion is reduced.
	setLocalClicks(t, true)
	w, d = quietWindow(t, 120, promptExpandTime/2)
	click(w, w.rowCentre(0), w.rowCentre(0))
	if _, done := d.Result(); done {
		t.Fatal("answered while opening")
	}
	w.l.reduced = true
	click(w, w.rowCentre(0), w.rowCentre(0))
	if r, _ := d.Result(); r.OptionID != "chatgpt" {
		t.Fatalf("reduced motion: %+v", r)
	}

	// Stop works at once, at any time, whoever sends it.
	w, d = quietWindow(t, 120, 0)
	setLocalClicks(t, false)
	w.press(w.g.stop.Min.Add(image.Pt(20, 20)), image.Point{}, 1)
	if !signalledStop(w.l.stop) {
		t.Fatal("Stop did not stop")
	}
	if r, _ := d.Result(); r.Status == PromptSelected {
		t.Fatal("Stop answered")
	}
}

func signalledStop(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func TestWaylandBadgeCollapseAndStates(t *testing.T) {
	setLocalClicks(t, true)
	w, d := quietWindow(t, 120, time.Second)
	if w.update(waylandBadgeUpdate{collapse: true}) == nil {
		t.Fatal("an open question was put away")
	}
	for _, mode := range []ControlMode{ControlStandby, ControlObserving, ControlControlling} {
		if w.update(waylandBadgeUpdate{mode: mode}) == nil {
			t.Fatalf("an open question gave way to %q", mode)
		}
	}
	d.SelectLocal(1)
	card := w.size
	if err := w.update(waylandBadgeUpdate{collapse: true}); err != nil {
		t.Fatal(err)
	}
	if w.answerable() || w.prompt == nil || w.mode != ControlStandby {
		t.Fatal("the closing card still takes answers, or is gone at once")
	}
	// The next call may start while the card closes. Present decides whether it
	// may use the badge at all.
	if err := w.update(waylandBadgeUpdate{mode: ControlControlling}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []ControlMode{ControlObserving, ControlControlling} {
		if (&waylandBadge{}).Present(t.Context(), mode) == nil {
			t.Fatalf("the badge stood for %q without a permitted call", mode)
		}
	}
	if err := w.update(waylandBadgeUpdate{mode: ControlObserving}); err != nil || w.answerable() || w.prompt == nil || w.mode != ControlObserving {
		t.Fatalf("a picture during the closing card: %v", err)
	}
	w.retract = time.Now().Add(-promptExpandTime)
	w.settle()
	if w.prompt != nil || !w.dirty {
		t.Fatal("the card did not close")
	}
	centre := w.at.X + w.size.X/2
	if err := w.layout(); err != nil {
		t.Fatal(err)
	}
	if w.size.X >= card.X || w.at.X+w.size.X/2 != centre {
		t.Fatalf("compact badge at %v size %v", w.at, w.size)
	}
}

func TestWaylandBadgeStaysSharpAndOnTheDisplay(t *testing.T) {
	for _, scale := range []int{120, 150, 160, 180, 200, 210, 240, 300, 360} {
		w, _ := quietWindow(t, scale, time.Second)
		for _, n := range []int{w.at.X, w.at.Y, w.size.X, w.size.Y} {
			if n*scale%120 != 0 {
				t.Errorf("scale %d/120: %v %v is not on whole pixels", scale, w.at, w.size)
				break
			}
		}
		if d := w.at.X + w.size.X/2 - 640; d < -8 || d > 8 || w.at.Y < badgeTopGap || w.at.Y > badgeTopGap+7 {
			t.Errorf("scale %d/120: badge at %v", scale, w.at)
		}
		for _, p := range []image.Point{{X: -500, Y: -500}, {X: 5000, Y: 5000}} {
			if r := (image.Rectangle{Max: w.size}).Add(w.clamp(p)); !r.In(image.Rectangle{Max: w.canvas}) {
				t.Errorf("scale %d/120: dragged off the display to %v", scale, r)
			}
		}
	}
	w, _ := quietWindow(t, 120, 0)
	w.canvas = image.Pt(200, 100)
	if err := w.layout(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a clipped question was shown: %v", err)
	}
}

func TestXcursorFiles(t *testing.T) {
	le := binary.LittleEndian
	picture := func(nominal, w, h uint32) []byte {
		b := make([]byte, 0, 36+w*h*4)
		for _, v := range []uint32{36, xcursorImage, nominal, 1, w, h, 1, 2, 0} {
			b = le.AppendUint32(b, v)
		}
		return append(b, bytes.Repeat([]byte{1, 2, 3, 4}, int(w*h))...)
	}
	small, large := picture(24, 4, 4), picture(48, 8, 8)
	file := []byte("Xcur")
	for _, v := range []uint32{16, 1, 2, xcursorImage, 24, 40, xcursorImage, 48, uint32(40 + len(small))} {
		file = le.AppendUint32(file, v)
	}
	file = append(append(file, small...), large...)
	for size, want := range map[int]int{16: 4, 24: 4, 40: 8, 96: 8} {
		if c, err := parseXcursor(file, size); err != nil || c.width != want || c.hotX != 1 || c.hotY != 2 || len(c.pix) != want*want*4 {
			t.Fatalf("size %d: %+v %v", size, c, err)
		}
	}
	for cut := range len(file) {
		_, _ = parseXcursor(file[:cut], 48) // never panics
	}
	if _, err := parseXcursor(file[:len(file)-1], 48); err == nil {
		t.Fatal("a cut picture was accepted")
	}

	dir := t.TempDir()
	for _, theme := range []string{"base", "child"} {
		if err := os.MkdirAll(filepath.Join(dir, theme, "cursors"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "child/index.theme"), []byte("[Icon Theme]\nInherits=base,child\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "base/cursors/pointer"), file, 0o600)
	if c, err := loadXcursor([]string{dir}, "child", 24, "pointer"); err != nil || c.width != 4 {
		t.Fatalf("inherited pointer: %+v %v", c, err)
	}
	for _, theme := range []string{"../child", "", ".", "missing"} {
		if _, err := loadXcursor([]string{filepath.Join(dir, "base")}, theme, 24, "pointer"); err == nil {
			t.Fatalf("theme %q was read", theme)
		}
	}
}

// mutterFixture plays the RemoteDesktop and ScreenCast interfaces of Mutter and
// the requests of the portal.
type mutterFixture struct {
	conn    *dbus.Conn
	mu      sync.Mutex
	open    map[string]bool // whether it was started
	casts   map[string]string
	request bool
	silent  bool
}

func (f *mutterFixture) set(name string, started bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open[name] = started
	_ = f.conn.Export(mutterFixtureSession{f, name}, mutterRemotePath+dbus.ObjectPath("/Session/"+name), mutterRemoteName+".Session")
	_ = f.conn.Export(mutterFixtureSession{f, name}, mutterRemotePath+dbus.ObjectPath("/Session/"+name), "org.freedesktop.DBus.Properties")
}

func (f *mutterFixture) end(name string) {
	f.mu.Lock()
	_, open := f.open[name]
	delete(f.open, name)
	f.mu.Unlock()
	if open {
		_ = f.conn.Emit(mutterRemotePath+dbus.ObjectPath("/Session/"+name), mutterRemoteName+".Session.Closed")
	}
}

func (f *mutterFixture) sessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.open))
}

type mutterFixtureSession struct {
	f    *mutterFixture
	name string
}

func (s mutterFixtureSession) NotifyPointerMotionRelative(dx, dy float64) *dbus.Error {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if dx != 0 || dy != 0 {
		return dbus.NewError("test.Moved", nil)
	}
	if !s.f.open[s.name] {
		return dbus.NewError("org.freedesktop.DBus.Error.Failed", []any{"Session not started"})
	}
	return dbus.NewError("org.freedesktop.DBus.Error.AccessDenied", []any{"Permission denied"})
}

func (s mutterFixtureSession) Get(_, _ string) (dbus.Variant, *dbus.Error) {
	return dbus.MakeVariant("id-" + s.name), nil
}

type mutterFixtureCast struct{ f *mutterFixture }

func (c mutterFixtureCast) CreateSession(options map[string]dbus.Variant, from dbus.Sender) (dbus.ObjectPath, *dbus.Error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	id, _ := options["remote-desktop-session-id"].Value().(string)
	name := strings.TrimPrefix(id, "id-")
	if started, open := c.f.open[name]; !open || started {
		return "/", dbus.NewError("org.freedesktop.DBus.Error.Failed", []any{"Remote desktop session already started"})
	}
	c.f.casts[string(from)] = name
	return mutterCastPath + "/Session/u1", nil
}

func (f *mutterFixture) introspect(path string) func() (string, *dbus.Error) {
	return func() (string, *dbus.Error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.silent {
			return "", dbus.NewError("org.freedesktop.DBus.Error.UnknownMethod", nil)
		}
		n := introspect.Node{}
		switch {
		case path == "sessions":
			for name := range f.open {
				n.Children = append(n.Children, introspect.Node{Name: name})
			}
		case path == "callers":
			n.Children = []introspect.Node{{Name: "1_5"}} // stays after its last request
		case f.request:
			n.Children = []introspect.Node{{Name: "token"}}
		}
		return introspect.NewIntrospectable(&n).Introspect()
	}
}

func mutterGuard(t *testing.T) (*mutterFixture, *localInputGuard, error) {
	t.Helper()
	address := startPrivateDBus(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", address)
	server, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	f := &mutterFixture{conn: server, open: map[string]bool{}, casts: map[string]string{}}
	for path, what := range map[dbus.ObjectPath]string{mutterRemotePath + "/Session": "sessions",
		portalDesktopPath + "/request": "callers", portalDesktopPath + "/request/1_5": "requests"} {
		if err := server.ExportMethodTable(map[string]any{"Introspect": f.introspect(what)}, path, "org.freedesktop.DBus.Introspectable"); err != nil {
			t.Fatal(err)
		}
	}
	if err := server.Export(mutterFixtureCast{f}, mutterCastPath, mutterCastName); err != nil {
		t.Fatal(err)
	}
	// A screen cast ends with its caller, and takes the remote session along.
	if err := server.AddMatchSignal(dbus.WithMatchInterface("org.freedesktop.DBus"), dbus.WithMatchMember("NameOwnerChanged")); err != nil {
		t.Fatal(err)
	}
	gone := make(chan *dbus.Signal, 64)
	server.Signal(gone)
	go func() {
		for signal := range gone {
			if len(signal.Body) != 3 || signal.Body[2] != "" {
				continue
			}
			f.mu.Lock()
			name, ok := f.casts[signal.Body[0].(string)]
			f.mu.Unlock()
			if ok {
				f.end(name)
			}
		}
	}()
	for _, name := range []string{mutterRemoteName, mutterCastName, portalDesktopName} {
		if reply, err := server.RequestName(name, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
			t.Fatal(reply, err)
		}
	}
	client, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	g, err := newLocalInputGuard(t.Context(), client)
	return f, g, err
}

func TestLocalInputGuard(t *testing.T) {
	if _, err := os.Stat(uinputPath); err == nil {
		t.Log("this machine has " + uinputPath)
	}
	f, g, err := mutterGuard(t)
	if err != nil {
		t.Fatal(err)
	}
	expect := func(what string, want inputOrigin) {
		t.Helper()
		if got := g.look(); got != want {
			t.Fatalf("%s: %d, want %d", what, got, want)
		}
	}
	expect("an ordinary click", inputLocal)
	f.set("u7", true)
	expect("a click during a remote session", inputRemote)
	f.end("u7")
	expect("the session ended since", inputRemote)
	expect("nothing since", inputLocal)
	// Opened, clicked and closed between two looks.
	f.set("u8", true)
	f.end("u8")
	expect("a session that closed right after its click", inputRemote)
	expect("nothing since", inputLocal)

	// The shell restarted, or does not answer.
	f.mu.Lock()
	f.silent = true
	f.mu.Unlock()
	expect("no answer", inputUnknown)
	f.mu.Lock()
	f.silent = false
	f.mu.Unlock()
	expect("answers again", inputLocal)
	_, _ = f.conn.ReleaseName(mutterRemoteName)
	expect("a vanished shell", inputUnknown)
	if (*localInputGuard)(nil).look() != inputUnknown {
		t.Fatal("no guard counted as local")
	}
}

// A dialog of GNOME that the person cancelled leaves a session behind that
// nobody can end. It would keep every badge from being answered until the person
// signs out.
func TestLocalInputGuardClearsLeftovers(t *testing.T) {
	before := leftoverTime
	leftoverTime = 60 * time.Millisecond
	defer func() { leftoverTime = before }()
	f, g, err := mutterGuard(t)
	if err != nil {
		t.Fatal(err)
	}
	f.set("u2", false)
	// Another program asks the person right now: the session can still start.
	f.mu.Lock()
	f.request = true
	f.mu.Unlock()
	for range 8 {
		if got := g.look(); got != inputLeftover {
			t.Fatalf("libei can click without a start: %d", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := f.sessions(); len(got) != 1 {
		t.Fatalf("the dialog of another program was ended: %v", got)
	}
	f.mu.Lock()
	f.request = false
	f.mu.Unlock()
	last := inputLeftover
	for end := time.Now().Add(3 * time.Second); last != inputLocal && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if last = g.look(); last == inputRemote {
			t.Fatal("clearing a leftover was taken for a remote session")
		}
	}
	if last != inputLocal || len(f.sessions()) != 0 {
		t.Fatalf("still blocked: %d, %v", last, f.sessions())
	}

	// One that works is never ended, however long it lasts.
	f.set("u3", true)
	f.set("u4", false)
	for end := time.Now().Add(400 * time.Millisecond); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if got := g.look(); got != inputRemote {
			t.Fatalf("a remote session counts as %d", got)
		}
	}
	if got := f.sessions(); !slices.Equal(got, []string{"u3"}) {
		t.Fatalf("%v", got)
	}
}

func TestClearMutterSessions(t *testing.T) {
	f, g, err := mutterGuard(t)
	if err != nil {
		t.Fatal(err)
	}
	f.set("u1", false)
	f.set("u2", true)
	f.set("u3", false) // of somebody else
	time.AfterFunc(80*time.Millisecond, func() { f.end("u2") })
	begin := time.Now()
	clearMutterSessions(t.Context(), g.conn, []string{"u1", "u2"})
	if got := f.sessions(); !slices.Equal(got, []string{"u3"}) || time.Since(begin) < 60*time.Millisecond {
		t.Fatalf("%v after %s", got, time.Since(begin))
	}
	if got := newMutterSession(t.Context(), g.conn, nil); !slices.Equal(got, []string{"u3"}) {
		t.Fatalf("%v", got)
	}
	f.set("u4", false)
	if got := newMutterSession(t.Context(), g.conn, nil); got != nil {
		t.Fatalf("two came, and Dotway took %v for its own", got)
	}
}

// The card says why a choice does not count, and takes one as soon as it can.
func TestWaylandBadgeExplainsAndCountsAgain(t *testing.T) {
	origin, previous := inputRemote, waylandInputOrigin
	waylandInputOrigin = func(*localInputGuard) inputOrigin { return origin }
	defer func() { waylandInputOrigin = previous }()
	click := func(w *badgeWindow, i int) {
		w.press(w.rowCentre(i), w.rowCentre(i), 1)
		w.release(w.rowCentre(i))
	}
	w, d := quietWindow(t, 120, time.Second)
	answerSyncs(t, w.c)
	plain := w.size
	if w.armed {
		t.Fatal("armed during a remote session")
	}
	click(w, 1)
	if err := w.layout(); err != nil {
		t.Fatal(err)
	}
	if _, done := d.Result(); done || w.explaining == "" || w.shown.note != w.explaining || w.size.Y <= plain.Y {
		t.Fatalf("done=%v, %q, %v then %v", done, w.explaining, plain, w.size)
	}
	remote := w.explaining
	origin = inputLeftover
	w.unclean = time.Now().Add(-2 * time.Second)
	if w.checkInput() || !w.relayout {
		t.Fatal("the reason did not change")
	}
	_ = w.layout()
	left := w.explaining
	w.unclean = time.Now().Add(-time.Minute)
	w.checkInput()
	_ = w.layout()
	if left == remote || w.explaining == left {
		t.Fatalf("%q %q %q", remote, left, w.explaining)
	}

	// Gone: not at once, because a click can still be on its way.
	origin = inputLocal
	if w.checkInput() {
		t.Fatal("armed at once")
	}
	click(w, 1)
	if _, done := d.Result(); done {
		t.Fatal("a click right after the session counted")
	}
	w.clean, w.explained = time.Now().Add(-time.Second), time.Now().Add(-time.Minute)
	if !armedWithin(w, time.Second) {
		t.Fatal("not armed again")
	}
	_ = w.layout()
	if w.explaining != "" || w.size != plain {
		t.Fatalf("%q %v", w.explaining, w.size)
	}
	click(w, 1)
	if _, done := d.Result(); done {
		t.Fatal("counted while the card changed its size")
	}
	// X between two looks.
	w.steady, w.choice, origin = time.Time{}, -1, inputRemote
	if w.checkInput(); w.choice != -1 {
		t.Fatal("a press on X was forgotten")
	}
	origin = inputLocal
	w.freshCard()
	w.steady = time.Time{}
	w.press(w.rowCentre(1), w.rowCentre(1), 1)
	origin = inputRemote // between press and release
	w.release(w.rowCentre(1))
	if _, done := d.Result(); done {
		t.Fatal("a session that came between press and release was missed")
	}
	origin = inputLocal
	w.freshCard()
	click(w, 1)
	if r, _ := d.Result(); r.Status != PromptSelected || r.OptionID != "claude" {
		t.Fatalf("%+v", r)
	}
}

// answerSyncs plays a compositor that has nothing else to say.
func answerSyncs(t *testing.T, c *wlConn) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wayland")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	c.sock, c.events = conn.(*net.UnixConn), make(chan wlEvent, 8)
	c.last = 100
	t.Cleanup(func() { _, _ = conn.Close(), server.Close() })
	go func() {
		head := make([]byte, 8)
		for {
			if _, err := io.ReadFull(server, head); err != nil {
				return
			}
			object, word := binary.NativeEndian.Uint32(head), binary.NativeEndian.Uint32(head[4:])
			body := make([]byte, word>>16-8)
			if _, err := io.ReadFull(server, body); err != nil {
				return
			}
			if object == 1 && word&0xffff == 0 { // wl_display.sync
				c.events <- wlEvent{object: binary.NativeEndian.Uint32(body)}
			}
		}
	}()
}

func armedWithin(w *badgeWindow, limit time.Duration) bool {
	for end := time.Now().Add(limit); !w.armed && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		w.checkInput()
	}
	return w.armed
}

// Every reason has its place on the card, in both languages and at each scale.
func TestBadgeExplanationsFit(t *testing.T) {
	previous := waylandInputOrigin
	waylandInputOrigin = func(*localInputGuard) inputOrigin { return inputLocal }
	defer func() { waylandInputOrigin = previous }()
	for _, scale := range []int{120, 150, 180, 210, 240} {
		for _, vietnamese := range []bool{true, false} {
			w, _ := quietWindow(t, scale, time.Second)
			w.l.vietnamese = &atomic.Bool{}
			w.l.vietnamese.Store(vietnamese)
			w.brush.vietnamese = w.l.vietnamese
			seen := map[string]bool{}
			for _, origin := range []inputOrigin{inputLocal, inputRemote, inputLeftover, inputUnknown} {
				for _, age := range []time.Duration{time.Second, time.Minute} {
					w.origin, w.explained, w.unclean = origin, time.Now(), time.Now().Add(-age)
					if origin == inputLocal {
						w.unclean = time.Time{}
					}
					if err := w.layout(); err != nil || w.explaining == "" || w.shown.note != w.explaining {
						t.Errorf("scale %d, reason %d: %v, %q", scale, origin, err, w.explaining)
					}
					seen[w.explaining] = true
				}
			}
			if len(seen) != 5 {
				t.Errorf("%d different texts", len(seen))
			}
		}
	}
}

func TestWaylandBadgeNeedsSettingAndMark(t *testing.T) {
	screen, remote := uint32(5), uint32(2)
	waylandPortalFixture(t, &screen, &remote)
	d, err := NewPromptDecision(askAIPrompt(), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	marked := WithLocalQuestion(t.Context())
	ask := ControlIndicatorRequest{Mode: ControlObserving, Prompt: d}
	refused := func(name string, lease ControlLease, err error) {
		t.Helper()
		if lease != nil || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: lease=%v err=%v", name, lease, err)
		}
	}
	lease, err := (x11{}).BeginControl(marked, ask)
	refused("another desktop", lease, err)
	if err := (x11{}).CheckCaptureSession(marked); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "not GNOME") {
		t.Fatalf("another desktop: %v", err)
	}
	onGNOME(t, true)
	lease, err = (x11{}).BeginControl(t.Context(), ask)
	refused("unmarked", lease, err)
	lease, err = (x11{}).BeginControl(marked, ControlIndicatorRequest{Mode: ControlControlling, Prompt: d})
	refused("controlling", lease, err)
	lease, err = (x11{}).BeginControl(marked, ControlIndicatorRequest{Mode: ControlObserving})
	refused("no question", lease, err)
	// This bus knows no login session, which counts as locked.
	lease, err = (x11{}).BeginControl(marked, ask)
	refused("unknown lock state", lease, err)
	if !errors.Is(err, ErrProtectedSurface) {
		t.Fatalf("unknown lock state: %v", err)
	}
	// The mark of a question is not the consent for a picture.
	if img, err := (x11{}).Capture(marked, nil); img != nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a question took a picture: %v %v", img, err)
	}
	if status := (x11{}).ConsentStatus(marked); len(status.QualifiedTargetKinds) != 0 || waylandCaptureQualified {
		t.Fatal("the question badge claims a qualification")
	}
}

func TestReducedMotionIsThePersonsChoice(t *testing.T) {
	previous := gsettingsPath
	t.Cleanup(func() { gsettingsPath = previous })
	gsettingsPath = filepath.Join(t.TempDir(), "gsettings")
	if _, known := userAnimations(t.Context()); known {
		t.Fatal("known without the program")
	}
	for out, want := range map[string][2]bool{"true": {true, true}, "false": {false, true}, "No such schema": {}} {
		script := "#!/bin/sh\n[ \"$*\" = \"get org.gnome.desktop.interface enable-animations\" ] && echo '" + out + "'\n"
		if err := os.WriteFile(gsettingsPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if on, known := userAnimations(t.Context()); on != want[0] || known != want[1] {
			t.Fatalf("%q gave %v %v", out, on, known)
		}
	}
}

func TestWaylandBadgeNeedsACompositor(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("WAYLAND_DISPLAY", "wayland-none")
	if _, err := dialWayland(); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", "relative")
	if _, err := dialWayland(); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
}

// The client never asks for what could read or control the desktop.
func TestWaylandBadgeBindsOnlyWhatItDraws(t *testing.T) {
	source, err := os.ReadFile("wayland_badge_window_linux.go")
	if err != nil {
		t.Fatal(err)
	}
	var bound []string
	for _, part := range strings.Split(string(source), `bind("`)[1:] {
		bound = append(bound, part[:strings.IndexByte(part, '"')])
	}
	slices.Sort(bound)
	want := []string{"wl_compositor", "wl_seat", "wl_shm", "wl_subcompositor", "wp_fractional_scale_manager_v1", "wp_viewporter", "xdg_wm_base"}
	if !slices.Equal(bound, want) {
		t.Fatalf("bound %v", bound)
	}
}

// One frame of the opening motion, painted and copied for the compositor.
func BenchmarkWaylandBadgeFrame(b *testing.B) {
	for _, scale := range []int{120, 180, 240} {
		b.Run(strconv.Itoa(scale*100/120)+"%", func(b *testing.B) {
			d, _ := NewPromptDecision(askAIPrompt(), time.Now().Add(time.Minute))
			l := &waylandBadge{prompt: d, stop: make(chan struct{})}
			w := &badgeWindow{l: l, c: &wlConn{}, scale: scale, mode: ControlObserving, prompt: d, hover: noChoice, canvas: image.Pt(1280, 688), maximized: true}
			if err := w.layout(); err != nil {
				b.Fatal(err)
			}
			px := image.Pt(w.pixels(w.size.X), w.pixels(w.size.Y))
			pix := make([]byte, px.X*px.Y*4)
			for b.Loop() {
				w.started = time.Now().Add(-300 * time.Millisecond)
				copyBadge(pix, px, w.picture(false))
			}
		})
	}
}
