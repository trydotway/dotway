//go:build linux && !android && cgo && pipewire

package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
	"github.com/godbus/dbus/v5"
)

// inputStage is a real GNOME Shell 46 in the test container with a synthetic
// program. The portal and the person in its dialogs are portal_stand_in.py.
type inputStage struct {
	t        *testing.T
	v        *visionRuntime
	registry *engine.Registry
	ctx      context.Context
	dir      string
	blocked  atomic.Bool
	stops    atomic.Int32
	shot     int
}

type inputApp struct {
	Entry, Text   string
	Clicks, Right int
	Double        int
	Scroll        int
	Drag          [][2]int
	Shortcuts     []string
	Keys          []string
	Active        bool
	Places        map[string][2]int
	Size          [2]int
}

func newInputStage(t *testing.T, devices computer.InputDevices) *inputStage {
	s := newDesktopStage(t, t.TempDir())
	s.share(permitScreen, 0)
	if devices != 0 {
		s.share(permitInput, devices)
	}
	return s
}

// share is as if the person had pressed Allow on the badge: an injected click never
// counts there, see TestWaylandNativeBadgeRefusesInjectedClicks.
func (s *inputStage) share(kind permissionKind, devices computer.InputDevices) computer.InputGrant {
	s.t.Helper()
	owner, err := s.v.screenShareOwner(s.ctx, kind)
	if err != nil {
		s.t.Fatal(err)
	}
	if kind == permitScreen {
		held, err := s.v.shares.AskScreenShare(computer.WithPortalDisplayObservation(s.ctx), owner)
		if err != nil {
			s.t.Fatal(err)
		}
		_ = held.Close()
		return computer.InputGrant{}
	}
	held, err := s.v.inputs.AskInputShare(computer.WithPortalInput(s.ctx), owner, devices)
	if err != nil {
		s.t.Fatal(err)
	}
	if held.Remembered() {
		_ = held.Close()
		return held.Grant()
	}
	book := &s.v.permission.kind[permitInput]
	book.held, book.heldOwner, book.heldTimer = held, owner, time.AfterFunc(time.Minute, func() {})
	return held.Grant()
}

// newDesktopStage is an Agent with this state folder, without any permission yet.
func newDesktopStage(t *testing.T, state string) *inputStage {
	s := &inputStage{t: t, dir: os.Getenv("DOTWAY_WAYLAND_TEST_INPUT_DIR")}
	if s.dir == "" {
		t.Skip("run input.sh in the throwaway GNOME")
	}
	t.Setenv("HOME", "/tmp/home") // of the settings there
	t.Setenv("XDG_CONFIG_HOME", "/tmp/home/.config")
	native := computer.New()
	s.v = &visionRuntime{
		backend: native, scopes: deviceGrant{}, shares: native.(computer.ScreenShares), inputs: native.(computer.InputShares),
		blocked: s.blocked.Load, localStop: func() { s.stops.Add(1); s.blocked.Store(true) }, stateRevision: func() int64 { return 1 },
		desk: &ScreenPermissionDesk{StateDir: state, Version: "test", Device: "fixture-device", Owner: ownerBinding("owner", "fixture-device")},
	}
	var err error
	if s.registry, err = engine.NewRegistry(); err != nil {
		t.Fatal(err)
	}
	if err := registerVisionRuntime(s.registry, s.v); err != nil {
		t.Fatal(err)
	}
	s.ctx = engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "owner", DeviceID: "fixture-device", SessionID: "one", ComputerUse: true, SessionDone: t.Context().Done()})
	t.Cleanup(s.v.revokePresentation)
	return s
}

func (s *inputStage) app() (a inputApp) {
	s.t.Helper()
	time.Sleep(700 * time.Millisecond) // it draws in software here, and lags behind
	var before []byte
	for range 40 { // until it says the same twice: a busy computer shows a long text in parts
		raw, err := os.ReadFile(os.Getenv("DOTWAY_WAYLAND_TEST_APP"))
		a = inputApp{}
		if err == nil && json.Unmarshal(raw, &a) == nil && a.Size[0] > 0 && bytes.Equal(raw, before) {
			return a
		}
		before = raw
		time.Sleep(200 * time.Millisecond)
	}
	s.t.Fatal("the test program does not answer")
	return a
}

// at is a place of the program on the display: it is maximized below the bar.
func (s *inputStage) at(what string) (x, y float64) {
	a := s.app()
	p := a.Places[what]
	return float64(p[0]), float64(p[1] + 800 - a.Size[1])
}

func (s *inputStage) use(actions ...map[string]any) (map[string]any, time.Duration) {
	return s.useWith(map[string]any{"mode": "full"}, actions...)
}

func (s *inputStage) useWith(observe map[string]any, actions ...map[string]any) (map[string]any, time.Duration) {
	s.t.Helper()
	list := []any{}
	for _, a := range actions {
		list = append(list, a)
	}
	begin := time.Now()
	result, err := s.registry.Call(s.ctx, "desktop.use", map[string]any{"contract": 2.0, "actions": list, "observe": observe})
	took := time.Since(begin)
	if err != nil {
		return map[string]any{"error": err.Error()}, took
	}
	answer := result.(map[string]any)
	state := answer["structuredContent"].(map[string]any)
	for _, part := range answer["content"].([]any) {
		if p := part.(map[string]any); p["type"] == "image" {
			s.shot++
			raw, _ := base64.StdEncoding.DecodeString(p["data"].(string))
			state["raw"] = raw
			_ = os.WriteFile(filepath.Join(s.dir, strings.ReplaceAll(s.t.Name(), "/", "-")+"-"+string(rune('a'+s.shot%26))+".jpg"), raw, 0o600)
		}
	}
	return state, took
}

func (s *inputStage) ready(state map[string]any, took time.Duration) {
	s.t.Helper()
	if state["status"] != "ready" {
		delete(state, "raw")
		raw, _ := json.Marshal(state)
		s.t.Fatalf("%s", raw)
	}
	s.t.Logf("%v in %s", state["summary"], took.Round(time.Millisecond))
}

// quiet: no session that could click may be left when a question comes, or the
// person's answer on the badge would not count.
func (s *inputStage) quiet() {
	s.t.Helper()
	s.v.releaseInput()
	bus, err := dbus.SessionBus()
	if err != nil {
		s.t.Fatal(err)
	}
	var raw string
	if err := bus.Object("org.gnome.Mutter.RemoteDesktop", "/org/gnome/Mutter/RemoteDesktop/Session").Call("org.freedesktop.DBus.Introspectable.Introspect", 0).Store(&raw); err == nil && strings.Contains(raw, "<node name=") {
		s.t.Errorf("an input session is still open: %s", raw)
	}
}

func clickAt(x, y float64) map[string]any { return map[string]any{"type": "click", "x": x, "y": y} }
func writing(text string) map[string]any  { return map[string]any{"type": "type", "text": text} }
func pressing(keys string) map[string]any { return map[string]any{"type": "key", "keys": keys} }

func (s *inputStage) look() {
	s.t.Helper()
	if _, err := s.registry.Call(s.ctx, "screen.capture", map[string]any{}); err != nil {
		s.t.Fatal(err)
	}
}

const bothDevices = computer.InputPointer | computer.InputKeyboard

func TestWaylandNativeInput(t *testing.T) {
	s := newInputStage(t, bothDevices)
	x, y := s.at("entry")
	// Nothing goes out before the AI has seen the screen.
	if state, _ := s.useWith(map[string]any{"mode": "none"}, clickAt(x, y)); state["code"] != "STALE_FRAME" || s.app().Active && s.app().Entry != "" {
		t.Fatalf("a click without a picture: %v", state["code"])
	}
	s.look()
	if state, _ := s.useWith(map[string]any{"mode": "none"}, writing("nowhere")); state["code"] != "FOCUS_UNKNOWN" || state["effect_dispatched"] != false {
		t.Fatalf("keys without a click: %v", state)
	}
	plain := "Hello, World! 0123 {[(<@#$%^&*>)]} ~`|\\ \"it's\" a_b-c=d+e;f:g?h/i."
	s.ready(s.use(clickAt(x, y), writing(plain)))
	if got := s.app().Entry; got != plain {
		t.Fatalf("got  %q\nwant %q", got, plain)
	}
	// The keyboard is still where the AI clicked.
	s.ready(s.use(pressing("ctrl+a"), writing("again")))
	if got := s.app().Entry; got != "again" {
		t.Fatalf("got %q", got)
	}
	x, y = s.at("text")
	mixed := "Trường Sơn đông nắng tây mưa — ếch ộp, 你好, Ünï, 🙂"
	s.ready(s.use(clickAt(x, y), writing(mixed+"\nline two\tend")))
	if got := s.app().Text; got != mixed+"\nline two\tend" {
		t.Fatalf("got  %q\nwant %q", got, mixed+"\nline two\tend")
	}
	s.ready(s.use(pressing("ctrl+s"), pressing("shift+left"), pressing("ctrl+shift+s")))
	if got := s.app().Shortcuts; strings.Join(got, " ") != "<Control>s <Shift><Control>s" && strings.Join(got, " ") != "<Control>s <Shift><Control>S" {
		t.Fatalf("shortcuts %v", got)
	}
	for _, keys := range []string{"super+l", "alt+tab", "alt+f2", "ctrl+alt+t", "alt+f4"} {
		if state, _ := s.use(pressing(keys)); !strings.Contains(state["error"].(string), "SYSTEM_SHORTCUT") {
			t.Errorf("%s: %v", keys, state)
		}
	}

	bx, by := s.at("button")
	double := clickAt(bx, by)
	double["count"] = 2.0
	s.ready(s.use(clickAt(bx, by)))
	s.ready(s.use(double))
	if got := s.app().Clicks; got != 3 {
		t.Fatalf("%d clicks", got)
	}
	ax, ay := s.at("area")
	right := clickAt(ax, ay)
	right["button"] = "right"
	s.ready(s.use(right))
	s.ready(s.use(map[string]any{"type": "drag", "from": []any{ax - 200, ay - 30}, "to": []any{ax + 220, ay + 40}}))
	a := s.app()
	if a.Right != 1 || len(a.Drag) < 5 {
		t.Fatalf("right %d drag %v", a.Right, a.Drag)
	}
	if end := a.Drag[len(a.Drag)-1]; abs(end[0]-420) > 3 || abs(end[1]-70) > 3 {
		t.Fatalf("the drag ended at %v", end)
	}
	sx, sy := s.at("scroller")
	s.ready(s.use(map[string]any{"type": "scroll", "x": sx, "y": sy, "dy": -5.0}))
	if got := s.app().Scroll; got <= 0 {
		t.Fatalf("scrolled to %d", got)
	}
	if s.stops.Load() != 0 {
		t.Fatal("Stop was pressed")
	}
	s.quiet()
}

// The sign lies above the programs, keeps lying there when the AI brings one
// forward, and never takes the keyboard from it. A click of the AI on the place
// below it must neither press Stop nor move the sign.
func TestWaylandNativeInputPassesTheBadge(t *testing.T) {
	s := newInputStage(t, bothDevices)
	for i, x := range []float64{badgeStopX, 575, 640, badgeStopX - 6, badgeStopX + 6} {
		if i%2 == 0 {
			s.v.revokePresentation()
		}
		s.look()
		if i == 0 {
			s.shotNow("before")
		}
		if state, _ := s.use(clickAt(x, badgeStopY)); state["status"] != "ready" {
			t.Fatalf("%v: %v %v", x, state["code"], state["error"])
		}
		if s.stops.Load() != 0 {
			t.Fatalf("%v: the click of the AI pressed Stop", x)
		}
		s.above(fmt.Sprintf("after the click at %v", x))
		if a := s.app(); !a.Active {
			t.Fatalf("%v: the program below the badge lost the keyboard", x)
		}
	}
	// GNOME's own Stop is in the top bar as well, and takes the permission back.
	s.shotNow("both-stops")
	left, right := 1279, 900
	ended := s.v.portal.parked.session.Ended()
	for x := left; x > right && !signalled(ended); x -= 14 {
		// GNOME's Stop ends every session, that of this click too.
		if err := pressAt(x, 14); err != nil {
			t.Logf("Stop of GNOME at %d: %v", x, err)
			time.Sleep(500 * time.Millisecond)
		}
	}
	time.Sleep(portalLockSettles + 500*time.Millisecond)
	if state, _ := s.use(clickAt(600, 300)); !strings.Contains(fmt.Sprint(state["error"]), "stopped the control in the top bar") {
		t.Fatalf("after Stop in the top bar: %v", state)
	}
	if _, err := os.Stat(InputShareFile(s.v.desk.StateDir)); err == nil {
		t.Fatal("the permission is still there")
	}
	// The badge of a new call is on top, and its Stop works.
	s.v.revokePresentation()
	s.look()
	s.shotNow("badge")
	if err := pressAt(badgeStopX, badgeStopY); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if s.stops.Load() == 0 {
		t.Fatal("Stop does not work after input")
	}
	if state, _ := s.use(clickAt(600, 300)); !strings.Contains(state["error"].(string), "Computer Use is off") {
		t.Fatalf("after Stop: %v", state)
	}
	if entries, _ := filepath.Glob(filepath.Join(s.v.desk.StateDir, "*-share.json")); len(entries) != 0 {
		t.Fatalf("Stop left %v", entries)
	}
}

// stopPixels is the place of Stop on the compositor's own picture.
func (s *inputStage) stopPixels(name string) image.Image {
	s.t.Helper()
	s.shotNow(name)
	file, err := os.Open(filepath.Join(s.dir, name+".png"))
	if err != nil {
		s.t.Fatal(err)
	}
	defer file.Close()
	img, err := png.Decode(file)
	if err != nil {
		s.t.Fatal(err)
	}
	return img
}

// showsStop: a white disc with a dark square in it, red while the pointer rests
// there. Nothing else in these tests looks like that.
func showsStop(img image.Image) bool {
	white, square := 0, 0
	for y := -8; y < 8; y++ {
		for x := -8; x < 8; x++ {
			r, g, b, _ := img.At(badgeStopX+x, badgeStopY+y).RGBA()
			r, g, b = r>>8, g>>8, b>>8
			switch inside := max(x, -x-1) < 4 && max(y, -y-1) < 4; {
			case inside && (r+g < 200 || r > 180 && g < 120 && b < 110):
				square++
			case max(x, -x-1) > 5 || max(y, -y-1) > 5:
				if r > 225 && g > 225 && b > 225 {
					white++
				}
			}
		}
	}
	return square >= 58 && white >= 100 // of 64 and 112
}

func (s *inputStage) above(when string) {
	s.t.Helper()
	if os.Getenv("DISPLAY") == "" {
		return // no Xwayland, no sign above the windows; the calls still work
	}
	if !showsStop(s.stopPixels("stop-now")) {
		s.shotNow("not-above")
		s.t.Fatalf("%s: the badge is not above the windows, see not-above.png", when)
	}
}

// The person asks for this one: whatever window the AI works in, the badge stays
// on it, and the window keeps the keyboard.
func TestWaylandNativeBadgeStaysAbove(t *testing.T) {
	s := newInputStage(t, bothDevices)
	x, y := s.at("entry")
	s.ready(s.use(map[string]any{"type": "observe", "mode": "full"}))
	s.above("after a look")
	s.ready(s.use(clickAt(x, y), writing("một")))
	s.above("after a click and typing in the program")
	if a := s.app(); !a.Active || a.Entry != "một" {
		t.Fatalf("%+v", a)
	}

	// A new badge does not take the keyboard, so the AI goes on typing without
	// another click. After an ordinary window it has to click again.
	s.v.revokePresentation()
	s.look()
	state, _ := s.useWith(map[string]any{"mode": "none"}, writing(" hai"))
	if os.Getenv("DISPLAY") == "" {
		if state["code"] != "FOCUS_UNKNOWN" {
			t.Fatalf("keys after an ordinary window: %v", state)
		}
	} else if a := s.app(); state["status"] != "ready" || a.Entry != "một hai" {
		t.Fatalf("typing on under a new badge: %v %+v", state, a)
	}

	// While the AI types.
	long := strings.Repeat("abcdefghij", 30)
	during := make(chan image.Image, 1)
	go func() {
		time.Sleep(1500 * time.Millisecond)
		during <- s.stopPixels("stop-during")
	}()
	s.ready(s.use(clickAt(x, y), pressing("ctrl+a"), writing(long)))
	if !showsStop(<-during) && os.Getenv("DISPLAY") != "" {
		t.Error("the badge is not above the window while the AI types")
	}
	got := s.app().Entry
	for range 12 { // it draws every letter in software
		if got == long {
			break
		}
		got = s.app().Entry
	}
	if got != long {
		t.Fatalf("typed %d of %d letters", len(got), len(long))
	}

	// Another program comes to the front, then fills the whole screen. Some
	// programs, and some versions of Chrome, are X11 programs as the badge is.
	kinds := []string{"window", "fullscreen"}
	if os.Getenv("DISPLAY") != "" {
		kinds = append(kinds, "window-x11", "fullscreen-x11")
	}
	for _, kind := range kinds {
		other := exec.Command("/usr/bin/python3", "-c", `
import sys, gi
gi.require_version("Gtk", "4.0")
from gi.repository import Gtk
app = Gtk.Application(application_id="dev.dotway.qa.other")
def show(app):
    w = Gtk.ApplicationWindow(application=app, title="Other")
    w.set_child(Gtk.Label(label="Another program"))
    w.fullscreen() if sys.argv[1].startswith("fullscreen") else w.maximize()
    w.present()
app.connect("activate", show)
app.run([])`, kind)
		backend := "wayland"
		if strings.HasSuffix(kind, "-x11") {
			backend = "x11"
		}
		other.Env = append(os.Environ(), "GDK_BACKEND="+backend)
		if err := other.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2500 * time.Millisecond)
		s.shotNow("other-" + kind)
		s.above("with another program in front, " + kind)
		s.look() // a click needs a picture with the new window in it
		s.ready(s.use(clickAt(640, 500)))
		s.above("after a click in it, " + kind)
		s.v.revokePresentation()
		s.look()
		s.above("a new badge, " + kind)
		_ = other.Process.Kill()
		_, _ = other.Process.Wait()
		time.Sleep(700 * time.Millisecond)
		if a := s.app(); !a.Active && os.Getenv("DISPLAY") != "" {
			t.Errorf("the keyboard did not go back to the program below, %s", kind)
		}
	}

	// The badge is in no picture of the AI, and comes back after each.
	for i := range 25 {
		state, took := s.use(map[string]any{"type": "observe", "mode": "full"})
		s.ready(state, took)
		img, _, err := image.Decode(bytes.NewReader(state["raw"].([]byte)))
		if err != nil {
			t.Fatal(err)
		}
		if showsStop(img) {
			t.Fatalf("picture %d shows the badge", i)
		}

		if i%5 == 0 {
			s.above("after a picture")
		}
	}
	if s.stops.Load() != 0 {
		t.Fatal("Stop was pressed")
	}
	if a := s.app(); a.Entry != long {
		t.Fatalf("something else was typed: %q", a.Entry)
	}
	if os.Getenv("DISPLAY") == "" {
		return
	}
	if err := pressAt(badgeStopX, badgeStopY); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if s.stops.Load() == 0 {
		t.Fatal("Stop does not work above a program")
	}
}

// Where Stop of the badge is on the display of 1280x800, see before.png.
const (
	badgeStopX = 714
	badgeStopY = 110
)

func pressAt(x, y int) error {
	const name = "org.gnome.Mutter.RemoteDesktop"
	desktop, err := dbus.ConnectSessionBus()
	if err != nil {
		return err
	}
	defer desktop.Close()
	var path dbus.ObjectPath
	if err := desktop.Object(name, "/org/gnome/Mutter/RemoteDesktop").Call(name+".CreateSession", 0).Store(&path); err != nil {
		return err
	}
	for _, step := range []struct {
		method string
		args   []any
	}{
		{"Start", nil}, {"NotifyPointerMotionRelative", []any{1.0, 1.0}}, {"NotifyPointerMotionRelative", []any{5000.0, 5000.0}},
		{"NotifyPointerMotionRelative", []any{float64(x - 1279), float64(y - 799)}},
		{"NotifyPointerButton", []any{int32(0x110), true}}, {"NotifyPointerButton", []any{int32(0x110), false}},
	} {
		if err := desktop.Object(name, path).Call(name+".Session."+step.method, 0, step.args...).Err; err != nil {
			return err
		}
		time.Sleep(60 * time.Millisecond)
	}
	return nil
}

// shotNow is a picture of the compositor itself, with the badge in it.
func (s *inputStage) shotNow(name string) {
	bus, err := dbus.SessionBus()
	if err != nil {
		return
	}
	var ok bool
	var file string
	_ = bus.Object("org.gnome.Shell.Screenshot", "/org/gnome/Shell/Screenshot").Call("org.gnome.Shell.Screenshot.Screenshot", 0, false, false, filepath.Join(s.dir, name+".png")).Store(&ok, &file)
}

func TestWaylandNativeInputWrongPlace(t *testing.T) {
	s := newInputStage(t, bothDevices)
	s.look()
	before := s.app()
	// Another window covers the place that the AI saw.
	other := exec.Command("/usr/bin/python3", "-I", "/qa/native/input_app.py", filepath.Join(t.TempDir(), "other.json"), "Another window")
	other.Env = append(os.Environ(), "GDK_BACKEND=wayland")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	time.Sleep(3 * time.Second)
	x, y := s.at("button")
	state, _ := s.use(clickAt(x, y))
	// The two windows look the same but for their title: the same place is
	// there, and nothing on Wayland tells them apart. So the picture decides.
	t.Logf("same looking window: %v %v", state["status"], state["code"])
	_ = other.Process.Kill()
	time.Sleep(time.Second)
	if after := s.app(); after.Clicks != before.Clicks {
		t.Fatalf("the covered window got the click")
	}
	s.look()
	drawn := exec.Command("/usr/bin/python3", "-I", "-c", `
import gi
gi.require_version("Gtk", "4.0")
gi.require_version("Gdk", "4.0")
from gi.repository import Gdk, Gtk
def go(app):
    css = Gtk.CssProvider(); css.load_from_string(".area { background: #e64d33; }")
    Gtk.StyleContext.add_provider_for_display(Gdk.Display.get_default(), css, 800)
    w = Gtk.ApplicationWindow(application=app, title="Dialog"); w.maximize()
    w.set_child(Gtk.Box(css_classes=["area"])); w.present()
app = Gtk.Application(); app.connect("activate", go); app.run([])`)
	drawn.Env = append(os.Environ(), "GDK_BACKEND=wayland")
	if err := drawn.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = drawn.Process.Kill(); _ = drawn.Wait() }()
	time.Sleep(3 * time.Second)
	state, _ = s.use(clickAt(x, y))
	if state["code"] != "STALE_FRAME" || state["effect_dispatched"] != false || state["raw"] == nil {
		delete(state, "raw")
		t.Fatalf("a click on a place that changed: %v", state)
	}
}

func TestWaylandNativeInputStopsAtOnce(t *testing.T) {
	bus, err := dbus.ConnectSystemBus()
	if err != nil {
		t.Skip(err)
	}
	defer bus.Close()
	t.Run("Computer Use off in the middle", func(t *testing.T) {
		s := newInputStage(t, bothDevices)
		s.look()
		x, y := s.at("entry")
		time.AfterFunc(2200*time.Millisecond, func() { s.blocked.Store(true) })
		state, took := s.use(clickAt(x, y), pressing("ctrl+a"), writing(strings.Repeat("abcdefghij", 30)))
		if state["status"] != "stopped" || state["code"] != "COMPUTER_USE_DISABLED" || took > 6*time.Second {
			delete(state, "raw")
			t.Fatalf("%v after %s", state, took)
		}
		time.Sleep(2 * time.Second) // the program draws what it already has
		got := len(s.app().Entry)
		if later := len(s.app().Entry); later != got || got == 0 || got == 300 {
			t.Fatalf("%d characters, later %d", got, later)
		}
		t.Logf("%d of 300 characters", got)
		s.quiet()
	})
	t.Run("locked", func(t *testing.T) {
		s := newInputStage(t, bothDevices)
		s.look()
		session := dbus.ObjectPath(os.Getenv("DOTWAY_WAYLAND_TEST_LOGIND_SESSION"))
		lock := func(on bool) {
			if err := bus.Object("org.freedesktop.login1", session).Call("org.freedesktop.login1.Session.SetLockedHint", 0, on).Err; err != nil {
				t.Fatal(err)
			}
		}
		x, y := s.at("button")
		before := s.app().Clicks
		lock(true)
		state, _ := s.use(clickAt(x, y))
		lock(false)
		if text, _ := state["error"].(string); !strings.Contains(text, "locked") || s.app().Clicks != before {
			t.Fatalf("%v", state)
		}
	})
	t.Run("the mouse alone", func(t *testing.T) {
		s := newInputStage(t, computer.InputPointer)
		s.look()
		x, y := s.at("button")
		before := s.app().Clicks
		s.ready(s.use(clickAt(x, y)))
		state, _ := s.use(clickAt(x, y), writing("no"))
		if text, _ := state["error"].(string); !strings.Contains(text, "INPUT_PERMISSION_PARTIAL") || s.app().Clicks != before+1 {
			t.Fatalf("%v", state)
		}
	})
}

func TestWaylandNativeParts(t *testing.T) {
	s := newInputStage(t, 0)
	x, y := s.at("area")
	result, err := s.registry.Call(s.ctx, "screen.capture_region", map[string]any{"x": x - 100, "y": y - 30, "width": 200.0, "height": 60.0, "format": "png"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(result.(map[string]any)["content"].([]any)[0].(map[string]any)["data"].(string))
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil || img.Bounds().Dx() != 200 || img.Bounds().Dy() != 60 {
		t.Fatalf("%v %v", img, err)
	}
	for _, p := range []image.Point{{X: 2, Y: 2}, {X: 100, Y: 30}, {X: 198, Y: 58}} {
		if r, g, b, _ := img.At(p.X, p.Y).RGBA(); r>>8 > 60 || g>>8 < 90 || b>>8 < 180 {
			t.Fatalf("%v is %d %d %d, not the blue area", p, r>>8, g>>8, b>>8)
		}
	}
	if _, err := s.registry.Call(s.ctx, "screen.capture_region", map[string]any{"x": 1200.0, "y": 700.0, "width": 200.0, "height": 60.0}); !errors.Is(err, computer.ErrOutsideShare) {
		t.Fatalf("outside of the display: %v", err)
	}

	// One window, chosen by the person in the dialog.
	owner, _ := s.v.screenShareOwner(s.ctx, permitWindow)
	held, err := s.v.shares.AskScreenShare(computer.WithPortalDisplayObservation(s.ctx), owner)
	if err != nil {
		t.Fatal(err)
	}
	_ = held.Close()
	for range 2 {
		state, took := s.useWith(map[string]any{"mode": "none"}, map[string]any{"type": "observe", "mode": "window", "max_edge": 4096.0})
		s.ready(state, took)
		img, _, err := image.Decode(bytes.NewReader(state["raw"].([]byte)))
		if err != nil {
			t.Fatal(err)
		}
		a := s.app()
		if img.Bounds().Dx() < a.Size[0]-2 || img.Bounds().Dy() >= 800 || state["coordinate_space"] != nil {
			t.Fatalf("%v for a window of %v, places %v", img.Bounds(), a.Size, state["coordinate_space"])
		}
	}
	if entries, _ := filepath.Glob(filepath.Join(s.v.desk.StateDir, "*-share.json")); len(entries) != 2 {
		t.Fatalf("%v", entries)
	}
}

// person says how the person answers the next dialogs of the stand-in.
func person(t *testing.T, says string) {
	t.Helper()
	if err := os.WriteFile("/tmp/person", []byte(says), 0o600); err != nil {
		t.Fatal(err)
	}
}

// portalStarts counts what the portal started since the given line of its log:
// dialogs, restored sessions, and calls that it refused.
func portalStarts(t *testing.T, from int) (dialogs, restored, lines int, failed []string) {
	t.Helper()
	raw, _ := os.ReadFile("/tmp/portal.log")
	all := slices.DeleteFunc(strings.Split(string(raw), "\n"), func(line string) bool { return line == "" })
	for _, line := range all[min(from, len(all)):] {
		var note struct {
			Start, Failed, Why string
			Restored           bool
		}
		if json.Unmarshal([]byte(line), &note) != nil {
			continue
		}
		switch {
		case note.Failed != "":
			failed = append(failed, note.Failed+": "+note.Why)
		case note.Start != "" && note.Restored:
			restored++
		case note.Start != "":
			dialogs++
		}
	}
	return dialogs, restored, len(all), failed
}

// One answer of the person, in one dialog of GNOME, for the pictures of the whole
// display, the mouse and the keyboard.
func TestWaylandNativeTogether(t *testing.T) {
	state := t.TempDir()
	person(t, "share")
	s := newDesktopStage(t, state)
	_, _, from, _ := portalStarts(t, 0)
	if grant := s.share(permitInput, bothDevices); grant.Devices != bothDevices || !grant.Pictures || !grant.Clipboard {
		t.Fatalf("%+v", grant)
	}
	if _, err := os.Stat(ScreenShareFile(state)); err == nil {
		t.Fatal("a second permission was stored")
	}

	s.look()
	s.shotNow("together")
	x, y := s.at("text")
	// Three texts that the layout cannot type, one after the other in one session.
	want := ""
	for i, text := range []string{"Trường Sơn đông nắng tây mưa. ", "Ai chưa đến đó như chưa rõ mình. ", "你好 🙂"} {
		want += text
		actions := []map[string]any{writing(text)}
		if i == 0 {
			actions = append([]map[string]any{clickAt(x, y)}, actions...)
		}
		s.ready(s.use(actions...))
		if got := s.app().Text; got != want {
			t.Fatalf("text %d:\ngot  %q\nwant %q", i+1, got, want)
		}
	}
	if s.v.portal.parked == nil {
		t.Fatal("no session waits for the next call")
	}
	bx, by := s.at("button")
	s.ready(s.use(clickAt(bx, by)))
	ax, ay := s.at("area")
	s.ready(s.use(map[string]any{"type": "drag", "from": []any{ax - 200, ay - 30}, "to": []any{ax + 220, ay + 40}}))
	if a := s.app(); a.Clicks != 1 || len(a.Drag) < 5 {
		t.Fatalf("%d clicks, drag %v", a.Clicks, a.Drag)
	}

	// Pictures out of the session that is open, and without one.
	took := func(name string) {
		var all []time.Duration
		for range 12 {
			begin := time.Now()
			if _, err := s.registry.Call(s.ctx, "screen.capture", map[string]any{}); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			all = append(all, time.Since(begin))
		}
		slices.Sort(all)
		t.Logf("pictures %s: median %s, slowest %s", name, all[len(all)/2].Round(time.Millisecond), all[len(all)-1].Round(time.Millisecond))
	}
	s.ready(s.use(clickAt(ax, ay)))
	_, before, _, _ := portalStarts(t, from)
	took("with the input session open")
	if _, after, _, _ := portalStarts(t, from); after != before {
		t.Errorf("%d more sessions for pictures", after-before)
	}
	// What the program shows now, not what it showed when the session began.
	s.ready(s.use(clickAt(x, y), pressing("ctrl+a"), pressing("backspace")))
	shot, _ := s.use(map[string]any{"type": "observe", "mode": "full"})
	empty, _, err := image.Decode(bytes.NewReader(shot["raw"].([]byte)))
	if err != nil {
		t.Fatal(err)
	}
	s.ready(s.use(writing(strings.Repeat("████ ", 12))))
	_ = s.app()
	shot, _ = s.use(map[string]any{"type": "observe", "mode": "full"})
	full, _, err := image.Decode(bytes.NewReader(shot["raw"].([]byte)))
	if err != nil {
		t.Fatal(err)
	}
	if sameImage(empty, full) {
		t.Error("the picture is an old one")
	}
	s.v.releaseInput()
	took("without an input session")
	s.quiet()

	// The Agent starts again: nobody is asked.
	again := newDesktopStage(t, state)
	again.look()
	again.ready(again.use(clickAt(bx, by)))
	if got := again.app().Clicks; got != 2 {
		t.Fatalf("%d clicks after a restart", got)
	}
	again.v.releaseInput()
	dialogs, restored, _, failed := portalStarts(t, from)
	if dialogs != 1 || len(failed) != 0 {
		t.Fatalf("%d dialogs, refused: %q", dialogs, failed)
	}
	t.Logf("%d dialog, %d sessions without one", dialogs, restored)

	// Taken back in Settings: both end, and the next picture asks on the badge.
	again.v.forgetByPerson(t.Context(), permitInput)
	if files, _ := filepath.Glob(filepath.Join(state, "*-share.json")); len(files) != 0 {
		t.Fatalf("still there: %v", files)
	}
	if _, err := again.registry.Call(again.ctx, "screen.capture", map[string]any{}); err == nil || !strings.Contains(err.Error(), "SCREEN_PERMISSION_PENDING") {
		t.Fatalf("a picture after it was taken back: %v", err)
	}
	again.shotNow("together-card")
	again.quiet()
	again.v.forgetByPerson(t.Context(), permitScreen) // ends the request
	if dialogs, _, _, _ := portalStarts(t, from); dialogs != 1 {
		t.Fatal("a dialog opened without the person")
	}
}

// The other answers that the same dialog allows.
func TestWaylandNativeTogetherOtherAnswers(t *testing.T) {
	defer person(t, "share")
	t.Run("the switch stays off", func(t *testing.T) {
		person(t, "share no-interaction")
		s := newDesktopStage(t, t.TempDir())
		if grant := s.share(permitInput, bothDevices); grant.Devices != 0 || !grant.Pictures {
			t.Fatalf("%+v", grant)
		}
		owner, _ := s.v.screenShareOwner(s.ctx, permitInput)
		if err := s.v.inputs.PicturesOnly(s.ctx, owner, s.v.of(permitScreen, owner)); err != nil {
			t.Fatal(err)
		}
		_, _, from, _ := portalStarts(t, 0)
		s.look()
		s.look()
		x, y := s.at("button")
		before := s.app().Clicks
		s.v.permission.kind[permitInput].last = permissionEnd{owner: owner, state: permissionDeclined, err: refusedInput, at: time.Now()}
		if state, _ := s.use(clickAt(x, y)); !strings.Contains(fmt.Sprint(state["error"]), "INPUT_PERMISSION_DECLINED") {
			t.Fatalf("%v", state)
		}
		if got := s.app().Clicks; got != before {
			t.Fatal("it clicked")
		}
		if dialogs, restored, _, failed := portalStarts(t, from); dialogs != 0 || restored < 2 || len(failed) != 0 {
			t.Fatalf("%d dialogs, %d restored, refused %q", dialogs, restored, failed)
		}
		s.quiet()
	})
	t.Run("no display", func(t *testing.T) {
		person(t, "share no-display")
		s := newDesktopStage(t, t.TempDir())
		owner, _ := s.v.screenShareOwner(s.ctx, permitInput)
		if _, err := s.v.inputs.AskInputShare(computer.WithPortalInput(s.ctx), owner, bothDevices); !errors.Is(err, computer.ErrNoDisplayChosen) {
			t.Fatal(err)
		}
		s.quiet()
	})
	t.Run("Cancel", func(t *testing.T) {
		person(t, "cancel")
		s := newDesktopStage(t, t.TempDir())
		owner, _ := s.v.screenShareOwner(s.ctx, permitInput)
		if _, err := s.v.inputs.AskInputShare(computer.WithPortalInput(s.ctx), owner, bothDevices); !errors.Is(err, computer.ErrConsentRequired) {
			t.Fatal(err)
		}
		if files, _ := filepath.Glob(filepath.Join(s.v.desk.StateDir, "*-share.json")); len(files) != 0 {
			t.Fatalf("stored %v", files)
		}
		s.quiet()
	})
	t.Run("without the tick", func(t *testing.T) {
		person(t, "share no-tick")
		s := newDesktopStage(t, t.TempDir())
		if grant := s.share(permitInput, bothDevices); !grant.Pictures || s.v.permission.kind[permitInput].held == nil {
			t.Fatalf("%+v", grant)
		}
		x, y := s.at("button")
		before := s.app().Clicks
		s.ready(s.use(map[string]any{"type": "observe", "mode": "full"}, clickAt(x, y)))
		if got := s.app().Clicks; got != before+1 {
			t.Fatalf("%d clicks", got-before)
		}
		s.quiet()
		if files, _ := filepath.Glob(filepath.Join(s.v.desk.StateDir, "*-share.json")); len(files) != 0 {
			t.Fatalf("stored %v", files)
		}
	})
	// Mutter does this while the screen is locked or blank. Found on a real GNOME:
	// GNOME kept the consent, and Dotway said that it was deleted there.
	t.Run("taken back while GNOME opens no session", func(t *testing.T) {
		person(t, "share")
		s := newDesktopStage(t, t.TempDir())
		s.share(permitInput, bothDevices)
		dir := s.v.desk.StateDir
		shellEval(t, "global.backend.get_remote_access_controller().inhibit_remote_access()")
		s.v.forgetByPerson(t.Context(), permitScreen)
		if files, _ := filepath.Glob(filepath.Join(dir, "*-share.json")); len(files) != 0 || computer.ShareLeftovers(dir) != 1 {
			t.Fatalf("%v, %d noted", files, computer.ShareLeftovers(dir))
		}
		if left := s.v.shares.ForgetLeftovers(s.ctx, dir); left != 1 {
			t.Fatalf("%d noted while it is still so", left)
		}
		shellEval(t, "global.backend.get_remote_access_controller().uninhibit_remote_access()")
		if left := s.v.shares.ForgetLeftovers(s.ctx, dir); left != 0 {
			t.Fatalf("%d noted after it", left)
		}
		s.quiet()
	})
	t.Run("Stop in the top bar", func(t *testing.T) {
		person(t, "share")
		s := newDesktopStage(t, t.TempDir())
		s.share(permitInput, bothDevices)
		s.look()
		s.ready(s.use(clickAt(600, 300)))
		ended := s.v.portal.parked.session.Ended()
		for x := 1279; x > 900 && !signalled(ended); x -= 14 {
			if err := pressAt(x, 14); err != nil {
				time.Sleep(500 * time.Millisecond) // GNOME's Stop ends that session too
			}
		}
		time.Sleep(portalLockSettles + 500*time.Millisecond)
		if files, _ := filepath.Glob(filepath.Join(s.v.desk.StateDir, "*-share.json")); len(files) != 0 {
			t.Fatalf("stored %v", files)
		}
		if _, err := s.registry.Call(s.ctx, "screen.capture", map[string]any{}); err == nil || !strings.Contains(err.Error(), "stopped the control in the top bar") {
			t.Fatalf("a picture after Stop in the top bar: %v", err)
		}
		if state, _ := s.use(clickAt(600, 300)); !strings.Contains(fmt.Sprint(state["error"]), "stopped the control in the top bar") {
			t.Fatalf("a click after Stop in the top bar: %v", state)
		}
	})
}

// answeredBadge is the real badge. The test answers its cards in the place of the
// person: an injected click never counts there.
type answeredBadge struct {
	computer.ControlIndicator
	cards chan *computer.PromptDecision
}

type answeredLease struct {
	computer.PromptCardLease
	b answeredBadge
}

func (b answeredBadge) BeginControl(ctx context.Context, r computer.ControlIndicatorRequest) (computer.ControlLease, error) {
	l, err := b.ControlIndicator.BeginControl(ctx, r)
	if err != nil || r.Prompt == nil {
		return l, err
	}
	b.cards <- r.Prompt
	return answeredLease{l.(computer.PromptCardLease), b}, nil
}

func (l answeredLease) ShowCard(ctx context.Context, card *computer.PromptDecision, aside bool) error {
	err := l.PromptCardLease.ShowCard(ctx, card, aside)
	if err == nil {
		l.b.cards <- card
	}
	return err
}

// The whole way with the real badge and the portal: the person presses Share and
// leaves the switch off. The badge has to say so and offer the dialog again. Found
// on a real GNOME: the open waiting card kept every later card away.
func TestWaylandNativeSwitchForgotten(t *testing.T) {
	defer person(t, "share")
	wait := permissionCallWait
	permissionCallWait = 200 * time.Millisecond
	t.Cleanup(func() { permissionCallWait = wait })
	for _, tc := range []struct {
		name       string
		vietnamese bool
		choice     int // on the card about the switch
	}{{"again-en", false, 0}, {"again-vi", true, 0}, {"view-en", false, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			person(t, "share no-interaction")
			s := newDesktopStage(t, t.TempDir())
			badge := answeredBadge{s.v.indicator, make(chan *computer.PromptDecision, 8)}
			s.v.indicator = badge
			var vietnamese atomic.Bool
			vietnamese.Store(tc.vietnamese)
			s.ctx = engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "owner", DeviceID: "fixture-device", SessionID: "one", ComputerUse: true, SessionDone: t.Context().Done(), BadgeVietnamese: &vietnamese})
			next := func(what string) *computer.PromptDecision {
				t.Helper()
				select {
				case card := <-badge.cards:
					return card
				case <-time.After(15 * time.Second):
					s.shotNow("no-card-" + tc.name)
					t.Fatalf("the badge never showed %s", what)
				}
				return nil
			}
			pending := func() {
				t.Helper()
				if _, err := s.registry.Call(s.ctx, "screen.capture", map[string]any{}); err == nil || !strings.Contains(err.Error(), "SCREEN_PERMISSION_PENDING") {
					t.Fatalf("a picture while the person is asked: %v", err)
				}
			}
			_, _, from, _ := portalStarts(t, 0)
			pending()
			if !next("the question").SelectLocal(0) {
				t.Fatal("no such choice")
			}
			next("that it waits")
			about := next("the card about the switch")
			pending() // an AI that calls meanwhile changes nothing
			time.Sleep(1300 * time.Millisecond)
			s.shotNow("switch-" + tc.name)
			if _, answered := about.Result(); answered {
				t.Fatal("the card about the switch went away by itself")
			}
			person(t, "share")
			if !about.SelectLocal(tc.choice) {
				t.Fatal("no such choice")
			}
			if tc.choice == 0 {
				next("that it waits again")
			}
			next("the result")
			time.Sleep(1300 * time.Millisecond)
			s.shotNow("result-" + tc.name)
			for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
				if !s.v.permissionPending() {
					break
				}
				if time.Now().After(end) {
					t.Fatal("the request did not end")
				}
			}
			s.look()
			x, y := s.at("button")
			before := s.app().Clicks
			state, _ := s.use(clickAt(x, y))
			clicks := s.app().Clicks - before
			if tc.choice == 0 && (state["status"] != "ready" || clicks != 1) || tc.choice == 1 && (clicks != 0 || !strings.Contains(fmt.Sprint(state["error"]), "INPUT_PERMISSION_DECLINED")) {
				t.Fatalf("%d clicks: %v %v", clicks, state["status"], state["error"])
			}
			if dialogs, _, _, failed := portalStarts(t, from); dialogs != 2-tc.choice || len(failed) != 0 {
				t.Fatalf("%d dialogs, refused %q", dialogs, failed)
			}
			s.quiet()
		})
	}
}

func shellEval(t *testing.T, script string) {
	t.Helper()
	bus, err := dbus.SessionBus()
	if err != nil {
		t.Fatal(err)
	}
	var ok bool
	var said string
	if err := bus.Object("org.gnome.Shell", "/org/gnome/Shell").Call("org.gnome.Shell.Eval", 0, script).Store(&ok, &said); err != nil || !ok {
		t.Fatalf("%v %v %s", err, ok, said)
	}
}

func sameImage(a, b image.Image) bool {
	if a.Bounds() != b.Bounds() {
		return false
	}
	for y := a.Bounds().Min.Y; y < a.Bounds().Max.Y; y += 3 {
		for x := a.Bounds().Min.X; x < a.Bounds().Max.X; x += 3 {
			r, _, _, _ := a.At(x, y).RGBA()
			q, _, _, _ := b.At(x, y).RGBA()
			if max(r, q)-min(r, q) > 0x3000 {
				return false
			}
		}
	}
	return true
}
