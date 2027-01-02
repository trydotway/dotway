package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"runtime"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

// actDesktop is a drawn desktop: a window with a list, a button and a text
// box. It records every input in order.
type actDesktop struct {
	desktopFixture
	size     image.Point
	origin   image.Point
	window   computer.Window
	hit      computer.Window
	scroll   int
	pressed  bool
	text     string
	noise    int // changes the look of the button
	deaf     bool
	events   []string
	hand     computer.HandState
	onEvent  func(string)
	elements []computer.SemanticElement
}

func newActDesktop() *actDesktop {
	w := computer.Window{Title: "fixture", Bounds: computer.Bounds{X: 100, Y: 0, Width: 1920, Height: 1080}, PID: 7,
		WindowID: strings.Repeat("1", 32), ScopeID: strings.Repeat("a", 32), RootOwnerID: strings.Repeat("1", 32), Controllable: true}
	return &actDesktop{desktopFixture: desktopFixture{available: true}, size: image.Pt(1920, 1080), origin: image.Pt(100, 0), window: w, hit: w}
}

func (d *actDesktop) record(event string) {
	d.events = append(d.events, event)
	if d.onEvent != nil {
		d.onEvent(event)
	}
}

func (d *actDesktop) CaptureNative(_ context.Context, region *image.Rectangle) (image.Image, error) {
	d.captures++
	img := image.NewRGBA(image.Rectangle{Max: d.size})
	fill := func(r image.Rectangle, c color.Color) {
		draw.Draw(img, r, image.NewUniform(c), image.Point{}, draw.Src)
	}
	fill(img.Rect, color.RGBA{245, 246, 248, 255})
	// Rows with different marks, so a scroll is visible and not periodic.
	for row := 0; row < 60; row++ {
		y := 60 + row*44 - d.scroll
		if y < 40 || y > d.size.Y-20 {
			continue
		}
		for word := 0; word < 9; word++ {
			seed := (row*7919 + word*104729) % 997
			fill(image.Rect(700+word*120, y, 700+word*120+20+seed%80, y+6+seed%9), color.RGBA{uint8(seed % 90), uint8(seed % 60), 40, 255})
		}
	}
	button := color.RGBA{40, 90, 200, 255}
	if d.pressed {
		button = color.RGBA{20, 160, 60, 255}
	}
	fill(image.Rect(200, 300, 420, 380), button)
	if d.noise > 0 {
		fill(image.Rect(200, 300, 420, 340), color.RGBA{uint8(200 + d.noise), 20, 20, 255})
	}
	fill(image.Rect(200, 500, 560, 540), color.White)
	for i := range d.text {
		fill(image.Rect(206+i*12, 508, 214+i*12, 530), color.Black)
	}
	return img, nil
}

func (d *actDesktop) Displays(context.Context) ([]computer.Display, error) {
	return []computer.Display{{ID: "main", Primary: true, Bounds: computer.Bounds{X: d.origin.X, Y: d.origin.Y, Width: d.size.X, Height: d.size.Y}}}, nil
}
func (d *actDesktop) ActiveWindow(context.Context) (computer.Window, error) { return d.window, nil }
func (d *actDesktop) WindowAt(context.Context, image.Point) (computer.Window, error) {
	return d.hit, nil
}
func (d *actDesktop) Hand(context.Context) (computer.HandState, error) { return d.hand, nil }
func (d *actDesktop) BorrowClick(ctx context.Context, p image.Point, button string, count int) error {
	if err := actCheckInput(ctx, p); err != nil {
		return err
	}
	if !d.deaf && p.Sub(d.origin).In(image.Rect(200, 300, 420, 380)) {
		d.pressed = !d.pressed
	}
	d.record(fmt.Sprintf("click %s %d %v", button, count, p))
	return nil
}
func (d *actDesktop) BorrowScroll(ctx context.Context, p image.Point, dy int) error {
	if err := actCheckInput(ctx, p); err != nil {
		return err
	}
	if !d.deaf {
		d.scroll += dy
	}
	d.record(fmt.Sprintf("scroll %d", dy))
	return nil
}
func (d *actDesktop) Move(_ context.Context, p image.Point) error {
	d.record(fmt.Sprintf("move %v", p))
	return nil
}
func (d *actDesktop) Scroll(context.Context, image.Point, int, int) error { return nil }
func (d *actDesktop) Key(_ context.Context, chord computer.KeyChord) error {
	if chord.String() == "ctrl+a" && !d.deaf {
		d.text = ""
	}
	d.record("key " + chord.String())
	return nil
}
func (d *actDesktop) Type(_ context.Context, text string, _ time.Duration) error {
	if !d.deaf {
		d.text += text
	}
	d.record("type " + text)
	return nil
}
func (d *actDesktop) FindElements(context.Context, computer.Window, computer.SemanticQuery, func() error) ([]computer.SemanticElement, error) {
	return d.elements, nil
}
func (d *actDesktop) ReadElement(context.Context, computer.Window, computer.SemanticQuery, computer.SemanticElement, func() error) (computer.SemanticValue, error) {
	return computer.SemanticValue{}, computer.ErrUnavailable
}

func actCheckInput(ctx context.Context, p image.Point) error {
	return computer.CheckInputForTest(ctx, p)
}

func newActRuntime(d *actDesktop) *visionRuntime {
	return &visionRuntime{backend: d, scopes: deviceGrant{}, blocked: func() bool { return false }, stateRevision: func() int64 { return 1 }, actPlatform: "linux"}
}

func act(t *testing.T, v *visionRuntime, args map[string]any) (state map[string]any, text string, picture image.Image) {
	t.Helper()
	return actAs(t, t.Context(), v, args)
}

func actAs(t *testing.T, ctx context.Context, v *visionRuntime, args map[string]any) (state map[string]any, text string, picture image.Image) {
	t.Helper()
	result, err := v.desktopAct(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	response := result.(map[string]any)
	for _, item := range response["content"].([]any) {
		block := item.(map[string]any)
		if block["type"] == "text" {
			text = block["text"].(string)
			continue
		}
		if block["mimeType"] != "image/jpeg" {
			t.Fatalf("picture type %v", block["mimeType"])
		}
		raw, err := base64.StdEncoding.DecodeString(block["data"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if picture, err = jpeg.Decode(bytes.NewReader(raw)); err != nil {
			t.Fatal(err)
		}
	}
	return response["structuredContent"].(map[string]any), text, picture
}

func actStepsArg(steps ...map[string]any) map[string]any {
	list := make([]any, len(steps))
	for i, s := range steps {
		if _, ok := s["effect"]; !ok {
			s["effect"] = "none"
		}
		list[i] = s
	}
	return map[string]any{"steps": list}
}

// The button's centre is pixel (310, 340) of 1920x1080.
func actClickButton() map[string]any {
	return map[string]any{"action": "click", "x": 161.46, "y": 314.8}
}

func TestDesktopActLookIsTheWholeDisplayAsJPEG(t *testing.T) {
	d := newActDesktop()
	v := newActRuntime(d)
	for range 2 { // asking to look always returns a picture
		state, text, picture := act(t, v, map[string]any{})
		if picture == nil || picture.Bounds().Dx() != 1440 || picture.Bounds().Dy() != 810 {
			t.Fatalf("picture = %v (%s)", picture, text)
		}
		if state["status"] != "ready" || state["effect_dispatched"] != false {
			t.Fatalf("state = %v", state)
		}
	}
	if len(d.events) != 0 {
		t.Fatalf("looking sent input: %v", d.events)
	}
}

func TestDesktopActNeedsAPictureFirst(t *testing.T) {
	d := newActDesktop()
	state, _, picture := act(t, newActRuntime(d), actStepsArg(actClickButton()))
	if state["status"] != "blocked" || state["code"] != "LOOK_FIRST" || state["retryable"] != true || picture == nil || len(d.events) != 0 {
		t.Fatalf("state=%v events=%v", state, d.events)
	}
}

func TestDesktopActClickTypeAndReport(t *testing.T) {
	d := newActDesktop()
	v := newActRuntime(d)
	act(t, v, nil)
	state, text, picture := act(t, v, actStepsArg(actClickButton(),
		map[string]any{"action": "press", "text": "Primary + A"}, map[string]any{"action": "type", "text": "xin chào"}))
	all, _ := parseActChord("Primary + A", runtime.GOOS) // Command on a Mac
	if got := strings.Join(d.events, "|"); got != "click left 1 (410,340)|key "+all.String() {
		t.Fatalf("events = %s", got)
	}
	// Select all in an empty box shows nothing, so the text must not follow.
	if state["code"] != "NO_VISIBLE_CHANGE" || state["status"] != "stopped" || state["completed"] != 1 || d.text != "" || picture == nil {
		t.Fatalf("state=%v text=%q said=%s", state, d.text, text)
	}
	state, text, _ = act(t, v, actStepsArg(map[string]any{"action": "type", "text": "xin chào"}))
	if state["status"] != "ready" || d.text != "xin chào" || !strings.HasPrefix(text, "The screen changed.") {
		t.Fatalf("state=%v text=%q said=%s", state, d.text, text)
	}
	for _, receipt := range state["receipts"].([]map[string]any) {
		if strings.Contains(fmt.Sprint(receipt), "xin") {
			t.Fatalf("receipt holds typed text: %v", receipt)
		}
	}
}

func TestDesktopActClickStopsWhenTheTargetChanged(t *testing.T) {
	d := newActDesktop()
	v := newActRuntime(d)
	act(t, v, nil)
	d.noise = 30
	state, text, picture := act(t, v, actStepsArg(actClickButton(), map[string]any{"action": "type", "text": "x"}))
	if state["code"] != "TARGET_CHANGED" || state["status"] != "blocked" || len(d.events) != 0 || picture == nil || !strings.Contains(text, "skipped") {
		t.Fatalf("state=%v events=%v text=%s", state, d.events, text)
	}
	// The new picture is a valid base for the next decision.
	if state, _, _ = act(t, v, actStepsArg(actClickButton())); state["status"] != "ready" || len(d.events) != 1 {
		t.Fatalf("second try: %v %v", state, d.events)
	}
}

func TestDesktopActClickWithoutVisibleChangeIsNotRepeated(t *testing.T) {
	d := newActDesktop()
	d.deaf = true
	v := newActRuntime(d)
	act(t, v, nil)
	state, text, picture := act(t, v, actStepsArg(actClickButton()))
	if len(d.events) != 1 || state["effect_dispatched"] != true || state["retryable"] != false || !strings.Contains(text, "Do not repeat the click") {
		t.Fatalf("state=%v events=%v text=%s", state, d.events, text)
	}
	if picture != nil || !strings.Contains(text, "unchanged") {
		t.Fatalf("an unchanged picture was sent again: %s", text)
	}
}

func TestDesktopActScrollIsVerified(t *testing.T) {
	d := newActDesktop()
	v := newActRuntime(d)
	act(t, v, nil)
	step := func(dy int) map[string]any {
		return actStepsArg(map[string]any{"action": "scroll", "x": 600, "y": 500, "dy": dy})
	}
	if state, text, _ := act(t, v, step(300)); state["status"] != "ready" || d.scroll != 300 {
		t.Fatalf("scroll down: %v %s", state, text)
	}
	if state, text, _ := act(t, v, step(-300)); state["status"] != "ready" || d.scroll != 0 {
		t.Fatalf("scroll up: %v %s", state, text)
	}
	d.deaf = true
	if state, _, _ := act(t, v, step(300)); state["code"] != "SCROLL_UNCONFIRMED" || state["effect_dispatched"] != true {
		t.Fatalf("scroll at the end: %v", state)
	}
	// Something else changing meanwhile does not prove the scroll.
	d.onEvent = func(string) { d.pressed = !d.pressed }
	if state, _, _ := act(t, v, step(300)); state["code"] != "SCROLL_UNCONFIRMED" || state["effect_dispatched"] != true {
		t.Fatalf("a change elsewhere proved a scroll: %v", state)
	}
}

func TestDesktopActScrollInTheOtherDirectionDoesNotCount(t *testing.T) {
	d := newActDesktop()
	d.scroll = 600
	frame := func() *image.RGBA {
		img, _ := d.CaptureNative(t.Context(), nil)
		return actScale(img, actMaxEdge)
	}
	before := frame()
	d.scroll = 900
	after := frame()
	if !actScrollMoved(before, after, 600, 500, 300) || actScrollMoved(before, after, 600, 500, -300) || actScrollMoved(before, before, 600, 500, 300) {
		t.Fatal("direction was not told apart")
	}
	// A button that changed elsewhere is not a scroll.
	d.pressed = true
	other := frame()
	if actScrollMoved(after, other, 600, 500, 300) {
		t.Fatal("a change elsewhere counted as a scroll")
	}
}

func TestDesktopActStopsForThePerson(t *testing.T) {
	d := newActDesktop()
	v := newActRuntime(d)
	d.hand.Keys = []int{0x14} // already down before the call, as a lock or remapped key
	act(t, v, nil)
	d.onEvent = func(event string) {
		if event == "type b" {
			d.hand.Keys = []int{0x14, 0x41}
		}
	}
	state, _, _ := act(t, v, actStepsArg(map[string]any{"action": "type", "text": "abcd"}, actClickButton()))
	if state["code"] != "USER_TOOK_CONTROL" || d.text != "ab" || state["retryable"] != false {
		t.Fatalf("state=%v text=%q", state, d.text)
	}
	d.hand = computer.HandState{Shared: true}
	d.onEvent = func(string) { d.hand.Pointer = image.Pt(900, 900) }
	act(t, v, nil)
	d.events = nil
	state, _, _ = act(t, v, actStepsArg(actClickButton(), actClickButton()))
	if state["code"] != "USER_TOOK_CONTROL" || len(d.events) != 1 {
		t.Fatalf("moved pointer: %v %v", state, d.events)
	}
}

func TestDesktopActKeysStayInTheirWindow(t *testing.T) {
	d := newActDesktop()
	v := newActRuntime(d)
	act(t, v, nil)
	other := d.window
	other.WindowID = strings.Repeat("2", 32)
	d.window = other
	if state, _, _ := act(t, v, actStepsArg(map[string]any{"action": "type", "text": "secret"})); state["code"] != "TARGET_CHANGED" || len(d.events) != 0 {
		t.Fatalf("state=%v events=%v", state, d.events)
	}
}

func TestDesktopActPointerNeverReachesProtectedWindows(t *testing.T) {
	d := newActDesktop()
	v := newActRuntime(d)
	act(t, v, nil)
	d.hit.Controllable = false
	if state, _, _ := act(t, v, actStepsArg(actClickButton())); state["code"] != "UNCONTROLLABLE_WINDOW" || len(d.events) != 0 {
		t.Fatalf("state=%v events=%v", state, d.events)
	}
}

func TestDesktopActZoom(t *testing.T) {
	d := newActDesktop()
	v := newActRuntime(d)
	act(t, v, nil)
	zoom := func() map[string]any {
		return actStepsArg(map[string]any{"action": "zoom", "x": 100, "y": 250, "w": 200, "h": 200})
	}
	state, text, picture := act(t, v, zoom())
	if view := state["view"].(map[string]any); view["mode"] != "zoom" || picture.Bounds().Dx() != 384 || !strings.HasPrefix(text, "Close-up only.") {
		t.Fatalf("view=%v text=%s", view, text)
	}
	// (310, 340) is 61.5% and 32.4% of the way across 192..576 x 270..486.
	state, text, _ = act(t, v, actStepsArg(map[string]any{"action": "click", "x": 307, "y": 324}))
	if state["status"] != "ready" || d.events[0] != "click left 1 (410,340)" || !strings.Contains(text, "Full screen again.") {
		t.Fatalf("state=%v events=%v", state, d.events)
	}
	d.noise = 40
	if state, text, _ = act(t, v, zoom()); state["code"] != "TARGET_CHANGED" || !strings.Contains(text, "no close-up") {
		t.Fatalf("outdated zoom: %v %s", state, text)
	}
	for range actMaxZooms {
		act(t, v, zoom())
		act(t, v, actStepsArg(map[string]any{"action": "wait"}))
	}
}

func TestDesktopActViewBelongsToOneCaller(t *testing.T) {
	d := newActDesktop()
	v := newActRuntime(d)
	caller := func(actor string, session chan struct{}) context.Context {
		return engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: actor, DeviceID: "device", ComputerUse: true, SessionDone: session})
	}
	one, two := make(chan struct{}), make(chan struct{})
	actAs(t, caller("a", one), v, nil)
	for name, ctx := range map[string]context.Context{"actor": caller("b", one), "session": caller("a", two)} {
		if state, _, _ := actAs(t, ctx, v, actStepsArg(actClickButton())); state["code"] != "LOOK_FIRST" {
			t.Fatalf("another %s used the picture: %v", name, state)
		}
	}
	actAs(t, caller("a", one), v, nil)
	v.stopAllWatches() // what Local Stop runs
	if state, _, _ := actAs(t, caller("a", one), v, actStepsArg(actClickButton())); state["code"] != "LOOK_FIRST" || len(d.events) != 0 {
		t.Fatalf("the picture survived Local Stop: %v", state)
	}
}

func TestDesktopActControls(t *testing.T) {
	d := newActDesktop()
	element := func(id, name string, r image.Rectangle) computer.SemanticElement {
		return computer.SemanticElement{Owner: d.window, NativeID: id, Role: "button", Name: name, Bounds: r.Add(d.origin)}
	}
	d.elements = []computer.SemanticElement{element("1", "Save", image.Rect(200, 300, 420, 380)),
		element("2", "token: 12345678", image.Rect(500, 300, 620, 380)),
		element("3", "Under", image.Rect(800, 300, 900, 380)), element("4", "Over", image.Rect(800, 300, 900, 380))}
	v := newActRuntime(d)
	_, text, _ := act(t, v, map[string]any{"controls": true})
	if !strings.Contains(text, `["button","Save",161,315,"c`) || strings.Contains(text, "token") || strings.Contains(text, "Under") {
		t.Fatalf("controls = %s", text)
	}
	ref := text[strings.LastIndex(text, `"c`)+1:]
	ref = ref[:strings.Index(ref, `"`)]
	click := func() map[string]any { return actStepsArg(map[string]any{"action": "click_control", "ref": ref}) }
	if state, _, _ := act(t, v, click()); state["status"] != "ready" || d.events[0] != "click left 1 (410,340)" {
		t.Fatalf("state=%v events=%v", state, d.events)
	}
	if state, _, _ := act(t, v, click()); state["code"] != "STALE_ELEMENT" || len(d.events) != 1 {
		t.Fatalf("a used reference worked again: %v %v", state, d.events)
	}
}

func TestDesktopActRejectsBadCallsBeforeAnyInput(t *testing.T) {
	d := newActDesktop()
	v := newActRuntime(d)
	act(t, v, nil)
	good := actClickButton()
	good["effect"] = "none"
	for name, bad := range map[string]map[string]any{
		"unknown action":  {"action": "drag", "effect": "none"},
		"no effect":       {"action": "wait"},
		"wrong effect":    {"action": "wait", "effect": "maybe"},
		"outside":         {"action": "click", "x": 1001, "y": 5, "effect": "none"},
		"half a position": {"action": "scroll", "x": 5, "dy": 100, "effect": "none"},
		"far scroll":      {"action": "scroll", "dy": 3001, "effect": "none"},
		"extra field":     {"action": "wait", "text": "x", "effect": "none"},
		"path":            {"action": "open", "text": `C:\x.exe`, "effect": "none"},
		"presentation":    {"action": "record", "effect": "none"},
		"system keys":     {"action": "press", "text": "alt+tab", "effect": "none"},
		"zoom in a batch": {"action": "zoom", "x": 1, "y": 1, "w": 100, "h": 100, "effect": "none"},
	} {
		if _, err := v.desktopAct(t.Context(), map[string]any{"steps": []any{good, bad}}); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := v.desktopAct(t.Context(), map[string]any{"steps": []any{good, good, good, good, good, good, good, good, good}}); err == nil {
		t.Error("nine steps were accepted")
	}
	if len(d.events) != 0 {
		t.Fatalf("a rejected call sent %v", d.events)
	}
}

func TestDesktopActChords(t *testing.T) {
	for _, c := range []struct{ text, platform, want string }{
		{"primary+l", "windows", "ctrl+l"}, {"cmd+L", "darwin", "meta+l"}, {"primary+c", "darwin", "meta+c"}, {"cmd+shift+z", "darwin", "shift+meta+z"}, {"cmd+w", "darwin", "meta+w"}, {"Return", "linux", "enter"},
		{"page down", "linux", "pagedown"}, {"arrow_up", "linux", "up"}, {"ctrl + shift + tab", "windows", "ctrl+shift+tab"},
		{"primary+-", "windows", "ctrl+minus"}, {"primary+=", "windows", "ctrl+equal"}} {
		if chord, err := parseActChord(c.text, c.platform); err != nil || chord.String() != c.want {
			t.Errorf("%s on %s = %s, %v", c.text, c.platform, chord, err)
		}
	}
	for _, c := range [][2]string{{"win+r", "windows"}, {"cmd+tab", "darwin"}, {"cmd+q", "darwin"}, {"cmd+shift+4", "darwin"}, {"cmd+alt+esc", "darwin"}, {"ctrl+up", "darwin"}, {"ctrl+esc", "windows"}, {"ctrl++a", "linux"}, {"shift", "linux"}} {
		if chord, err := parseActChord(c[0], c[1]); err == nil {
			t.Errorf("%s on %s was accepted as %s", c[0], c[1], chord)
		}
	}
}

func TestActScaleIsAnAreaAverage(t *testing.T) {
	src := benchmarkUIFrame(1920, 1080)
	got, want := actScale(src, 1440), resizeAreaGeneric(src, 1440, 810)
	for i := range got.Pix {
		if desktopAbsInt(int(got.Pix[i])-int(want.Pix[i])) > 1 {
			t.Fatalf("byte %d is %d instead of %d", i, got.Pix[i], want.Pix[i])
		}
	}
	small := image.NewRGBA(image.Rect(0, 0, 640, 480))
	if out := actScale(small, 1440); out.Rect != small.Rect || &out.Pix[0] == &small.Pix[0] {
		t.Fatal("a small frame must be copied, not enlarged or shared")
	}
}

func TestDesktopActIsOffUntilEnabled(t *testing.T) {
	for value, want := range map[string]bool{"": false, "0": false, "1": true} {
		t.Setenv("DOTWAY_DESKTOP_ACT", value)
		registry, err := engine.NewRegistry()
		if err != nil {
			t.Fatal(err)
		}
		if err := registerVisionBackend(registry, newActDesktop()); err != nil {
			t.Fatal(err)
		}
		offered := false
		for _, tool := range registry.Tools() {
			offered = offered || tool.Name == "desktop.act"
		}
		if offered != want {
			t.Errorf("DOTWAY_DESKTOP_ACT=%q offers the tool: %v", value, offered)
		}
	}
}

func TestDesktopActNeedsTheOwnersGrant(t *testing.T) {
	d := newActDesktop()
	v := newActRuntime(d)
	v.calls = make(chan struct{}, 1)
	guarded := v.guard(v.desktopAct, "desktop.act", true)
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "a", DeviceID: "device", SessionDone: make(chan struct{})})
	if _, err := guarded(ctx, map[string]any{}); err == nil || d.captures != 0 {
		t.Fatalf("the screen was read without a grant: %v", err)
	}
	if mode, ok := desktopControlMode("desktop.act", actStepsArg(actClickButton())); !ok || mode != computer.ControlControlling {
		t.Fatalf("mode = %s", mode)
	}
	if mode, ok := desktopControlMode("desktop.act", map[string]any{}); !ok || mode != computer.ControlObserving {
		t.Fatalf("mode = %s", mode)
	}
}
