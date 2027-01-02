package tools

import (
	"context"
	"errors"
	"image"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

// ControlsNamed answers like a program that searches its own tree.
func (d *fieldDesktop) ControlsNamed(_ context.Context, w computer.Window, text string) ([]computer.Control, error) {
	if d.late > 0 {
		d.late--
		return nil, nil
	}
	var out []computer.Control
	a, b := d.part("a"), d.part("b")
	if d.unnamed {
		a.Name, b.Name = "", ""
	}
	for _, c := range append([]computer.Control{a, b, d.part("button")}, d.more...) {
		if strings.Contains(strings.ToLower(c.Name), strings.ToLower(text)) {
			out = append(out, c)
		}
	}
	return out, nil
}

func runNamed(t *testing.T, d *fieldDesktop, actions ...any) (map[string]any, []map[string]any) {
	t.Helper()
	_, state, receipts := runV2(t, d.runtime(), v2Args(actions...))
	return state, receipts
}

func click(text string) map[string]any { return map[string]any{"type": "click", "text": text} }
func write(text string) map[string]any { return map[string]any{"type": "type", "text": text} }

func TestClickByTextFillsAFormInOneBatch(t *testing.T) {
	d := newFieldDesktop("")
	d.late = 3 // the screen comes a little later
	got, receipts := runNamed(t, d, click("to"), write("Ann"), click("Subject:"), write("Lunch"), click("OPEN"))
	if got["status"] != "ready" || d.a != "Ann" || d.b != "Lunch" || !d.pressed {
		t.Fatalf("%v a=%q b=%q pressed=%v %v", got, d.a, d.b, d.pressed, d.events)
	}
	if receipts[0]["keyboard_in_target"] != true || receipts[0]["settle_deferred"] != true || receipts[1]["settle_deferred"] != true || receipts[4]["settle_deferred"] == true {
		t.Fatalf("only the last click has to wait for the picture: %v", receipts)
	}
}

func TestClickByTextClosesSuggestions(t *testing.T) {
	d := newFieldDesktop("window")
	got, receipts := runNamed(t, d, click("To"), write("Ann"), click("Subject"), write("Lunch"))
	if got["status"] != "ready" || d.a != "Ann" || d.b != "Lunch" || d.escape != 0 || receipts[2]["closed_suggestions"] != true {
		t.Fatalf("%v a=%q b=%q escape=%d %v", got, d.a, d.b, d.escape, d.events)
	}
	for lists, code := range map[string]string{"stubborn": "TARGET_COVERED", "page": "TARGET_COVERED"} {
		d := newFieldDesktop(lists)
		next := click("Subject")
		next["timeout_ms"] = 300
		if got, _ := runNamed(t, d, click("To"), write("Ann"), next, write("Lunch")); got["code"] != code || d.a != "Ann" || d.b != "" {
			t.Errorf("%s: %v a=%q b=%q", lists, got, d.a, d.b)
		}
	}
}

// judgingDesktop can tell a wrong answer of ControlAt from a real cover.
type judgingDesktop struct {
	*fieldDesktop
	front bool
	err   error
	asked []string
}

func (d *judgingDesktop) InFront(_ context.Context, w computer.Window, c, under computer.Control, p image.Point) (bool, error) {
	if w.WindowID != d.window.WindowID || p != middle(c.Bounds) {
		return false, errors.New("asked about another place")
	}
	d.asked = append(d.asked, c.Name+" under "+under.Name)
	return d.front, d.err
}

func TestClickByTextAsksAgainWhetherItIsCovered(t *testing.T) {
	for name, test := range map[string]struct {
		front bool
		err   error
		code  any
	}{
		"in front": {front: true},
		"covered":  {code: "TARGET_COVERED"},
		"unsure":   {front: true, err: computer.ErrUnavailable, code: "TARGET_COVERED"},
	} {
		// ControlAt names the list at the place of the second field.
		field := newFieldDesktop("page")
		field.open = true
		d := &judgingDesktop{fieldDesktop: field, front: test.front, err: test.err}
		v := newActRuntime(field.actDesktop)
		v.backend = d
		step := click("Subject")
		step["timeout_ms"] = 200
		_, got, _ := runV2(t, v, v2Args(step))
		if sent := len(d.events) > 0; got["code"] != test.code || sent != (test.code == nil) || len(d.asked) == 0 || d.asked[0] != "Subject under Ann" {
			t.Errorf("%s: %v %v %v", name, got, d.events, d.asked)
		}
	}
	// Nothing to ask where ControlAt agrees.
	d := &judgingDesktop{fieldDesktop: newFieldDesktop("")}
	v := newActRuntime(d.actDesktop)
	v.backend = d
	if _, got, _ := runV2(t, v, v2Args(click("Subject"))); got["status"] != "ready" || len(d.asked) != 0 {
		t.Errorf("%v %v", got, d.asked)
	}
}

func TestClickByTextFindsAFieldWithoutAName(t *testing.T) {
	d := newFieldDesktop("")
	d.unnamed = true
	words := func(id, name string, field image.Rectangle) computer.Control {
		return computer.Control{ID: id, Role: "text", Name: name, Bounds: image.Rect(field.Min.X, field.Min.Y-18, field.Min.X+60, field.Min.Y-2).Add(d.origin)}
	}
	d.more = []computer.Control{words("1", "Street", fieldA), words("2", "City", fieldB)}
	got, _ := runNamed(t, d, click("Street"), write("Ann"), click("City"), write("Lunch"))
	if got["status"] != "ready" || d.a != "Ann" || d.b != "Lunch" {
		t.Fatalf("%v a=%q b=%q %v", got, d.a, d.b, d.events)
	}
	left := []computer.Control{{Role: "edit", Bounds: fieldA}, {Role: "text", Name: "City", Bounds: image.Rect(100, 505, 150, 530)}, {Role: "text", Name: "Far", Bounds: image.Rect(200, 100, 260, 120)}}
	if got := withLabels(left)[0].Name; got != "City" {
		t.Errorf("label %q", got)
	}
}

func TestClickByTextSendsNothingWhenUnsure(t *testing.T) {
	twin := computer.Control{ID: "twin", Role: "button", Name: "Open", Bounds: image.Rect(700, 300, 800, 340)}
	for name, test := range map[string]struct {
		change func(*fieldDesktop)
		text   string
		code   string
	}{
		"missing":   {func(*fieldDesktop) {}, "Delete", "TEXT_NOT_FOUND"},
		"ambiguous": {func(d *fieldDesktop) { d.more = []computer.Control{twin} }, "Open", "TEXT_AMBIGUOUS"},
		"hidden": {func(d *fieldDesktop) {
			d.more = []computer.Control{{ID: "x", Role: "button", Name: "Delete", Hidden: true}}
		}, "Delete", "TEXT_NOT_FOUND"},
		"covered": {func(d *fieldDesktop) { d.lists, d.open = "page", true }, "Subject", "TARGET_COVERED"},
	} {
		d := newFieldDesktop("")
		test.change(d)
		step := click(test.text)
		step["timeout_ms"] = 200
		if name == "ambiguous" {
			step["timeout_ms"] = 5000
		}
		started := time.Now()
		got, _ := runNamed(t, d, step, write("wrong"))
		if got["status"] != "blocked" || got["code"] != test.code || len(d.events) != 0 || time.Since(started) > 2*time.Second {
			t.Errorf("%s: %v %v after %v", name, got, d.events, time.Since(started))
		}
	}
}

func TestClickByTextNamesWhatIsInSight(t *testing.T) {
	step := click("Compose")
	step["timeout_ms"] = 100
	_, receipts := runNamed(t, newFieldDesktop(""), step)
	message, _ := receipts[0]["message"].(string)
	for _, want := range []string{`1 edit "To"`, `2 edit "Subject"`, `3 button "Open"`} {
		if !strings.Contains(message, want) {
			t.Errorf("%q is missing in %q", want, message)
		}
	}
}

func TestWaitForAndVerifyVisibleText(t *testing.T) {
	d := newFieldDesktop("")
	d.late = 2
	got, _ := runNamed(t, d, map[string]any{"type": "wait_for", "condition": map[string]any{"text_visible": "Subject"}},
		map[string]any{"type": "verify", "condition": map[string]any{"text_visible": "Open"}})
	if got["status"] != "ready" {
		t.Fatal(got)
	}
	got, _ = runNamed(t, d, map[string]any{"type": "wait_for", "timeout_ms": 150, "condition": map[string]any{"text_visible": "Sent"}})
	if got["status"] != "verify_failed" || got["code"] != "WAIT_TIMEOUT" {
		t.Fatal(got)
	}
	got, _ = runNamed(t, d, map[string]any{"type": "verify", "condition": map[string]any{"text_visible": "Sent"}})
	if got["status"] != "verify_failed" || got["code"] != "VERIFY_FAILED" {
		t.Fatal(got)
	}
}

func TestPickNamed(t *testing.T) {
	at := func(id, role, name string, r image.Rectangle) computer.Control {
		return computer.Control{ID: id, Role: role, Name: name, Bounds: r}
	}
	row, inner, far := image.Rect(0, 0, 200, 40), image.Rect(10, 10, 60, 30), image.Rect(0, 100, 200, 140)
	for _, test := range []struct {
		text  string
		found []computer.Control
		want  string // "" for unsure
	}{
		{"inbox", []computer.Control{at("row", "list_item", "Inbox", row), at("link", "link", "Inbox", inner), at("words", "text", "Inbox", inner)}, "link"},
		{"Email", []computer.Control{at("label", "text", "Email *", row), at("field", "edit", "Email", far)}, "field"},
		{"Send", []computer.Control{at("a", "button", "Send", row), at("b", "button", "Send later", far)}, "a"},
		{"Send", []computer.Control{at("a", "button", "Send now", row), at("b", "button", "Send later", far)}, ""},
		{"Inbox", []computer.Control{at("a", "text", "Inbox", row), at("b", "button", "Inbox settings", far)}, ""},
		{"Inbox", []computer.Control{at("a", "text", "Inbox", row), at("b", "text", "Your inbox is empty", far)}, "a"},
		{"14:00", []computer.Control{at("cell", "data_item", "14:00", row), at("button", "button", "14:00", far)}, "button"},
		{"lịch", []computer.Control{at("a", "custom", "Mở Lịch", row)}, "a"},
	} {
		got, err := pickNamed(test.found, test.text)
		if got.ID != test.want || (test.want == "") != errors.Is(err, errNameTwice) {
			t.Errorf("%q: %q %v, want %q", test.text, got.ID, err, test.want)
		}
	}
}

func TestClickByTextArguments(t *testing.T) {
	for _, bad := range []map[string]any{
		{"type": "click", "text": ""}, {"type": "click", "text": " : "}, {"type": "click", "text": "Send", "x": 1, "y": 2},
		{"type": "click", "text": strings.Repeat("a", 300)}, {"type": "click", "x": 1, "y": 2, "timeout_ms": 500}, {"type": "click"},
	} {
		if validateV2Action(bad) == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}
