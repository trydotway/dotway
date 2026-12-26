package tools

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"slices"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

var (
	fieldA    = image.Rect(200, 500, 560, 540)
	fieldB    = image.Rect(200, 560, 560, 600)
	fieldList = image.Rect(240, 545, 500, 640)
	fieldSend = image.Rect(200, 300, 420, 380)
)

// fieldDesktop has two fields and a button. Typing into the first field can
// open a list over the second one, like the suggestions of a browser.
type fieldDesktop struct {
	*actDesktop
	lists   string // "window", "stubborn" (ignores Escape), "page", "invisible", "" for none
	open    bool
	focus   string
	a, b    string
	label   string // of the button
	escape  int    // Escape that reached the page
	ghost   bool   // Edge names a clicked suggestion as focused, but keys still go to the field
	flaw    int    // so many pictures miss the button
	asked   int
	cold    int  // so many answers name only the page
	late    int  // so many searches find nothing yet
	unnamed bool // the page gives its fields no name
	more    []computer.Control
}

func newFieldDesktop(lists string) *fieldDesktop {
	return &fieldDesktop{actDesktop: newActDesktop(), lists: lists, label: "Open"}
}

func (d *fieldDesktop) runtime() *visionRuntime {
	v := newActRuntime(d.actDesktop)
	v.backend = d
	return v
}

func (d *fieldDesktop) CaptureNative(ctx context.Context, r *image.Rectangle) (image.Image, error) {
	img, err := d.actDesktop.CaptureNative(ctx, r)
	if err != nil {
		return nil, err
	}
	out := img.(*image.RGBA)
	fill := func(r image.Rectangle, c color.Color) {
		draw.Draw(out, r, image.NewUniform(c), image.Point{}, draw.Src)
	}
	for at, text := range map[image.Rectangle]string{fieldA: d.a, fieldB: d.b} {
		fill(at, color.White)
		for i := range text {
			fill(image.Rect(at.Min.X+6+i*12, at.Min.Y+8, at.Min.X+14+i*12, at.Min.Y+30), color.Black)
		}
	}
	if d.open && d.lists != "invisible" {
		fill(fieldList, color.RGBA{30, 30, 30, 255})
	}
	if d.flaw > 0 {
		d.flaw--
		fill(fieldSend, color.RGBA{245, 246, 248, 255})
	}
	return out, nil
}

func (d *fieldDesktop) separate() bool { return d.lists == "window" || d.lists == "stubborn" }

func (d *fieldDesktop) WindowAt(_ context.Context, p image.Point) (computer.Window, error) {
	if d.open && d.separate() && p.Sub(d.origin).In(fieldList) {
		w := d.window
		w.WindowID, w.Title, w.Bounds = strings.Repeat("9", 32), "", computer.BoundsOf(fieldList.Add(d.origin))
		return w, nil
	}
	return d.window, nil
}

func (d *fieldDesktop) BorrowClick(ctx context.Context, p image.Point, button string, count int) error {
	if err := actCheckInput(ctx, p); err != nil {
		return err
	}
	at := p.Sub(d.origin)
	switch {
	case d.open && at.In(fieldList):
		d.open = false // takes the click, the keyboard stays
		d.ghost = d.separate()
		d.record("list")
	case at.In(fieldA):
		d.focus = "a"
		d.record("a")
	case at.In(fieldB):
		d.focus = "b"
		d.record("b")
	case at.In(fieldSend):
		d.pressed = !d.pressed
		d.record("button")
	default:
		d.record("nothing")
	}
	return nil
}

func (d *fieldDesktop) ClickWithOptions(ctx context.Context, p image.Point, button string, count int, _ computer.Modifier) error {
	return d.BorrowClick(ctx, p, button, count)
}

func (d *fieldDesktop) Key(ctx context.Context, chord computer.KeyChord) error {
	if err := actCheckInput(ctx, d.origin.Add(image.Pt(10, 10))); err != nil {
		return err
	}
	if chord.Key == "escape" {
		if d.open && d.separate() {
			d.open = d.lists == "stubborn"
		} else {
			d.escape++
		}
	}
	d.record("key " + chord.String())
	return nil
}

func (d *fieldDesktop) Type(_ context.Context, text string, _ time.Duration) error {
	if d.focus == "b" {
		d.b += text
	} else {
		d.a += text
		d.open = d.lists != ""
	}
	d.record("type " + text)
	return nil
}

func (d *fieldDesktop) part(name string) computer.Control {
	switch name {
	case "a":
		return computer.Control{ID: "a", Role: "edit", Name: "To", Bounds: fieldA.Add(d.origin)}
	case "b":
		return computer.Control{ID: "b", Role: "edit", Name: "Subject", Bounds: fieldB.Add(d.origin)}
	case "button":
		return computer.Control{ID: "button", Role: "button", Name: d.label, Bounds: fieldSend.Add(d.origin)}
	}
	return computer.Control{ID: "page", Role: "document", Name: "Page", Bounds: image.Rectangle{Max: d.size}.Add(d.origin)}
}

func (d *fieldDesktop) ControlAt(_ context.Context, p image.Point) (computer.Control, error) {
	at := p.Sub(d.origin)
	switch {
	case d.open && at.In(fieldList):
		return computer.Control{ID: "list", Role: "list_item", Name: "Ann", Bounds: fieldList.Add(d.origin)}, nil
	case at.In(fieldA):
		return d.part("a"), nil
	case at.In(fieldB):
		return d.part("b"), nil
	case at.In(fieldSend):
		return d.part("button"), nil
	}
	return d.part(""), nil
}

func (d *fieldDesktop) FocusedControl(context.Context) (computer.Control, error) {
	if d.asked++; d.asked <= d.cold {
		return d.part(""), nil
	}
	if d.ghost {
		return computer.Control{ID: "item", Role: "custom", Name: "Ann", Bounds: fieldList.Add(d.origin)}, nil
	}
	return d.part(d.focus), nil
}

// The places in the pictures of the loop (1280 px) and in the grid of desktop.act.
const fillForm = "click 250 346\ntype Ann\nclick 250 386\ntype Lunch\n"

func runField(t *testing.T, d *fieldDesktop, request string, answers ...string) (loopResult, *loop, *scriptedMind) {
	t.Helper()
	mind := &scriptedMind{answers: answers}
	l := &loop{v: d.runtime(), mind: mind}
	res := l.do(t.Context(), request)
	l.idle.Wait()
	return res, l, mind
}

func TestLoopClosesSuggestionsOverTheNextField(t *testing.T) {
	d := newFieldDesktop("window")
	res, _, _ := runField(t, d, "fill the form", fillForm+"done Filled.")
	if d.a != "Ann" || d.b != "Lunch" || d.escape != 0 || res.Rounds != 1 || res.Stopped != "" || !slices.Equal(d.events, []string{"a", "type Ann", "key escape", "b", "type Lunch"}) {
		t.Fatalf("%+v a=%q b=%q escape=%d %v", res, d.a, d.b, d.escape, d.events)
	}
}

func TestLoopNeverTypesPastACoveredField(t *testing.T) {
	for lists, code := range map[string]string{"stubborn": actSaidCovered, "page": actSaidOwnInput, "invisible": actSaidField} {
		d := newFieldDesktop(lists)
		res, _, mind := runField(t, d, "fill the form", fillForm+"done Filled.", "say stopped")
		if d.a != "Ann" || d.b != "" || len(mind.asked) != 2 || !strings.HasPrefix(mind.asked[1], code) || res.Answer != "stopped" {
			t.Errorf("%s: %+v a=%q b=%q %v %v", lists, res, d.a, d.b, d.events, mind.asked)
		}
	}
}

func TestLoopTypesAfterAButtonThatKeepsTheKeyboard(t *testing.T) {
	d := newFieldDesktop("")
	d.label = "Bold"
	res, _, _ := runField(t, d, "write", "click 250 346\ntype one\nclick 200 223\ntype  two\ndone Written.")
	if d.a != "onetwo" || res.Stopped != "" || res.Rounds != 1 {
		t.Fatalf("%+v %q %v", res, d.a, d.events)
	}
}

func TestLoopLooksAgainAtAnIncompletePicture(t *testing.T) {
	d := newFieldDesktop("")
	mind := &scriptedMind{answers: []string{"click 200 223\ndone Opened."}}
	l := &loop{v: d.runtime(), mind: moving{mind, func() { d.flaw = 3 }}}
	res := l.do(t.Context(), "open it")
	l.idle.Wait()
	if res.Rounds != 1 || !d.pressed || res.Stopped != "" {
		t.Fatalf("%+v %v", res, mind.asked)
	}
}

func TestActClosesSuggestionsOverTheNextField(t *testing.T) {
	for _, lists := range []string{"window", "invisible"} {
		d := newFieldDesktop(lists)
		v := d.runtime()
		if _, err := v.desktopAct(t.Context(), map[string]any{}); err != nil {
			t.Fatal(err)
		}
		step := func(fields ...any) map[string]any {
			m := map[string]any{"effect": "none"}
			for i := 0; i < len(fields); i += 2 {
				m[fields[i].(string)] = fields[i+1]
			}
			return m
		}
		out, err := v.desktopAct(t.Context(), map[string]any{"steps": []any{
			step("action", "click", "x", 195.0, "y", 481.0), step("action", "type", "text", "Ann"),
			step("action", "click", "x", 195.0, "y", 537.0), step("action", "type", "text", "Lunch"),
		}})
		if err != nil {
			t.Fatal(err)
		}
		state := out.(map[string]any)["structuredContent"].(map[string]any)
		switch lists {
		case "window":
			if d.a != "Ann" || d.b != "Lunch" || state["completed"] != 4 {
				t.Errorf("a=%q b=%q %v %v", d.a, d.b, d.events, state)
			}
		default:
			if d.a != "Ann" || d.b != "" || state["code"] != "FIELD_UNCHANGED" || state["completed"] != 3 {
				t.Errorf("a=%q b=%q %v %v", d.a, d.b, d.events, state)
			}
		}
	}
}

func TestLoopAsksBeforeItSends(t *testing.T) {
	for name, c := range map[string]struct {
		label, answer string
		events        int // before the question
	}{
		"the label says so":        {"Send", "click 200 223\ndone Sent.", 0},
		"the model says so":        {"Go", "ask Send the form to Ann.\nclick 200 223\ndone Sent.", 0},
		"no label after typing":    {"", "click 250 346\ntype hi\nclick 200 223\ndone Sent.", 2},
		"return after typing":      {"Go", "click 250 346\ntype hi\nkey enter\ndone Sent.", 2},
		"a key that sends by rule": {"Go", "click 250 346\nkey ctrl+enter\ndone Sent.", 1},
	} {
		d := newFieldDesktop("")
		d.label = c.label
		res, l, mind := runField(t, d, "send it", c.answer, "done Sent.", "done Sent.")
		if res.Stopped != "NEEDS_APPROVAL" || res.Question == nil || len(d.events) != c.events || l.held == nil || !strings.HasSuffix(res.Answer, "Nothing was sent yet. Go on?") {
			t.Errorf("%s: %+v %v", name, res, d.events)
			continue
		}
		if strings.HasPrefix(c.answer, "ask") && res.Question.Model != "Send the form to Ann" {
			t.Errorf("%s: %+v", name, res.Question)
		}
		res = l.resume(t.Context(), true)
		l.idle.Wait()
		if res.Stopped != "" || res.Answer != "Sent." || len(d.events) != c.events+1 || len(mind.asked) != 2 || !strings.Contains(mind.asked[1], "carried out") {
			t.Errorf("%s: after yes %+v %v %v", name, res, d.events, mind.asked)
		}
		// One yes is good for one step.
		if again := l.resume(t.Context(), true); again.Stopped != "NO_QUESTION" || len(d.events) != c.events+1 {
			t.Errorf("%s: %+v %v", name, again, d.events)
		}
	}
}

func TestLoopSendsNothingWithoutAYes(t *testing.T) {
	ask := func() (*fieldDesktop, *loop, *scriptedMind) {
		d := newFieldDesktop("")
		d.label = "Gửi"
		res, l, mind := runField(t, d, "gửi đi", "click 200 223\ndone Sent.", "click 200 223\ndone Sent.", "say no")
		if res.Stopped != "NEEDS_APPROVAL" || res.Question.Control != `button "Gửi"` {
			t.Fatalf("%+v", res)
		}
		return d, l, mind
	}
	d, l, _ := ask()
	if res := l.resume(t.Context(), false); res.Stopped != "DECLINED" || len(d.events) != 0 {
		t.Fatalf("%+v %v", res, d.events)
	}
	d, l, _ = ask()
	l.held.until = time.Now().Add(-time.Second)
	if res := l.resume(t.Context(), true); res.Stopped != "NO_QUESTION" || len(d.events) != 0 {
		t.Fatalf("%+v %v", res, d.events)
	}
	d, l, _ = ask()
	l.do(t.Context(), "scroll down") // a new request drops the old question
	if res := l.resume(t.Context(), true); res.Stopped != "NO_QUESTION" || slices.Contains(d.events, "button") {
		t.Fatalf("%+v %v", res, d.events)
	}
	// What the owner agreed to is no longer there: another label, another look
	// or another window. Then the question comes again.
	for name, change := range map[string]func(*fieldDesktop){
		"label":  func(d *fieldDesktop) { d.label = "Xóa" },
		"look":   func(d *fieldDesktop) { d.noise = 1 },
		"window": func(d *fieldDesktop) { d.window.WindowID = strings.Repeat("3", 32) },
	} {
		d, l, mind := ask()
		change(d)
		res := l.resume(t.Context(), true)
		l.idle.Wait()
		if res.Stopped != "NEEDS_APPROVAL" || len(d.events) != 0 || !strings.HasPrefix(mind.asked[1], "The owner agreed to this command, but the screen changed") {
			t.Errorf("%s: %+v %v %v", name, res, d.events, mind.asked)
		}
	}
}

func TestLoopDoesNotAskWhenTheOwnerNamedTheKey(t *testing.T) {
	d := newFieldDesktop("")
	if res, _, _ := runField(t, d, "press ctrl+enter"); res.Stopped != "" || len(d.events) != 1 {
		t.Fatalf("%+v %v", res, d.events)
	}
}

func TestLoopNeedsToReadControls(t *testing.T) {
	d := newActDesktop() // tells nothing about its controls
	l := &loop{v: newActRuntime(d), mind: &scriptedMind{answers: []string{"click 192 223\ndone Ok."}}}
	if res := l.do(t.Context(), "press it"); res.Stopped != "UNAVAILABLE" || len(d.events) != 0 {
		t.Fatalf("%+v %v", res, d.events)
	}
}

func TestLoopWantsACommandAfterAsk(t *testing.T) {
	d := newFieldDesktop("")
	res, _, mind := runField(t, d, "send it", "ask Send it.\nlook", "say ok")
	if res.Rounds != 2 || !strings.HasPrefix(mind.asked[1], "After ask") || len(d.events) != 0 {
		t.Fatalf("%+v %v", res, mind.asked)
	}
}

func TestLoopLabels(t *testing.T) {
	for _, c := range []struct {
		role, name string
		typed, ask bool
	}{
		{"button", "Send", false, true}, {"button", "Gửi ‪(Ctrl-Enter)‬", false, true}, {"button", "GỬI NGAY", false, true},
		{"button", "Xóa", false, true}, {"button", "Xoá vĩnh viễn", false, true}, {"button", "Xóa", false, true}, // the last one decomposed
		{"button", "Yes, delete it", false, true}, {"button", "Pay $30.00", false, true}, {"button", "Mua ngay", false, true},
		{"button", "Place your order", false, true}, {"button", "Đặt hàng", false, true}, {"button", "Thanh toán", false, true},
		{"menu_item", "Move to trash", false, true}, {"menu_item", "Di chuyển đến…", false, true}, {"button", "Đăng bài", false, true},
		{"button", "Chuyển khoản", false, true}, {"button", "Submit", false, true}, {"link", "Remove", false, true}, {"text", "Send", false, true},
		{"button", "Reply", false, false}, {"button", "Reply", true, true}, {"button", "Xác nhận", true, true}, {"button", "Bình luận", true, true},
		{"button", "Sent", false, false}, {"button", "Đăng nhập", true, false}, {"button", "Sign in", true, false}, {"button", "Next", true, false},
		{"button", "Payments", false, false}, {"link", "How to send money abroad", false, false}, {"link", "Order history", false, false},
		{"tab_item", "Send", false, false}, {"edit", "Send to", true, false}, {"document", "Delete me", true, false},
		{"button", "Accept all", false, true}, {"button", "Hủy", true, false}, {"button", "Tiếp theo", true, false}, {"button", "Tạo mới", false, false},
		{"button", strings.Repeat("please send this ", 6), true, false},
	} {
		if got := loopClickRisk(computer.Control{ID: "x", Role: c.role, Name: c.name}, c.typed) != ""; got != c.ask {
			t.Errorf("%s %q typed=%v: ask=%v", c.role, c.name, c.typed, got)
		}
	}
	for _, c := range []struct {
		keys, role, name  string
		known, typed, ask bool
	}{
		{"enter", "edit", "Search", true, true, false}, {"enter", "edit", "Address and search bar", true, true, false},
		{"enter", "combo_box", "Tìm kiếm trên YouTube", true, true, false}, {"enter", "edit", "Message", true, true, true},
		{"enter", "edit", "Message", true, false, false}, {"enter", "", "", false, true, true}, {"enter", "", "", false, false, false},
		{"enter", "button", "Send", true, false, true}, {"enter", "button", "Next", true, true, false}, {"enter", "data_item", "A1", true, true, false},
		{"ctrl+enter", "edit", "Search", true, false, true}, {"shift+enter", "edit", "Message", true, true, false},
		{"delete", "edit", "To", true, true, false}, {"delete", "list_item", "report.docx", true, false, true}, {"delete", "", "", false, false, true},
		{"space", "button", "Send", true, false, true}, {"space", "edit", "Message", true, true, false}, {"space", "", "", false, true, false},
		{"down", "list_item", "x", true, true, false},
	} {
		chord, err := computer.ParseKeyChord(c.keys)
		if err != nil {
			t.Fatal(err)
		}
		if got := loopKeyRisk(chord, computer.Control{Role: c.role, Name: c.name}, c.known, c.typed) != ""; got != c.ask {
			t.Errorf("%s in %s %q known=%v typed=%v: ask=%v", c.keys, c.role, c.name, c.known, c.typed, got)
		}
	}
}

// sleeper is a desktop whose display is off.
type sleeper struct {
	*fieldDesktop
	dark, broken bool
	kept         int
}

func (d *sleeper) KeepDisplayOn(context.Context) (bool, error) {
	if d.kept++; d.broken {
		return false, fmt.Errorf("%w: asleep", computer.ErrUnavailable)
	}
	woken := d.dark
	d.dark = false
	return woken, nil
}

func (d *sleeper) CaptureNative(ctx context.Context, r *image.Rectangle) (image.Image, error) {
	if d.dark {
		return image.NewRGBA(image.Rectangle{Max: d.size}), nil
	}
	return d.fieldDesktop.CaptureNative(ctx, r)
}

func TestLoopWakesTheDisplay(t *testing.T) {
	d := &sleeper{fieldDesktop: newFieldDesktop(""), dark: true}
	v := d.runtime()
	v.backend = d
	l := &loop{v: v, mind: &scriptedMind{answers: []string{"click 200 223\ndone Opened."}}}
	res := l.do(t.Context(), "open it")
	l.idle.Wait()
	if d.dark || !d.pressed || d.kept < 2 || res.Rounds != 1 {
		t.Fatalf("%+v %+v", res, d)
	}
	d.broken = true
	if res := l.do(t.Context(), "scroll down"); res.Stopped == "" || len(d.events) != 1 {
		t.Fatalf("%+v %v", res, d.events)
	}
}

// The batches of desktop.use have the same gap. They stop instead of closing
// the list, because a caller may have aimed at the list itself.
func TestUseStopsBeforeTextInTheWrongField(t *testing.T) {
	batch := func(d *fieldDesktop, x, y int) (map[string]any, []map[string]any) {
		at := func(x, y int) map[string]any {
			return map[string]any{"type": "click", "x": x + d.origin.X, "y": y + d.origin.Y}
		}
		_, state, receipts := runV2(t, d.runtime(), v2Args(at(300, 520), map[string]any{"type": "type", "text": "Ann"},
			at(x, y), map[string]any{"type": "type", "text": "Lunch"}))
		return state, receipts
	}
	d := newFieldDesktop("window")
	state, receipts := batch(d, 300, 580)
	if d.a != "Ann" || d.b != "" || state["code"] != "FIELD_UNCHANGED" || receipts[3]["effect_dispatched"] != false {
		t.Fatalf("a=%q b=%q %v %v", d.a, d.b, d.events, state)
	}
	d = newFieldDesktop("invisible")
	d.cold = 4 // the first question to a browser
	if state, _ = batch(d, 300, 580); d.a != "Ann" || d.b != "" || state["code"] != "FIELD_UNCHANGED" {
		t.Fatalf("a=%q b=%q %v %v", d.a, d.b, d.events, state)
	}
	d = newFieldDesktop("")
	if state, _ = batch(d, 300, 580); d.a != "Ann" || d.b != "Lunch" || state["status"] != "ready" {
		t.Fatalf("a=%q b=%q %v %v", d.a, d.b, d.events, state)
	}
	d = newFieldDesktop("")
	if state, _ = batch(d, 300, 340); d.a != "AnnLunch" || state["status"] != "ready" {
		t.Fatalf("a=%q b=%q %v %v", d.a, d.b, d.events, state)
	}
}
