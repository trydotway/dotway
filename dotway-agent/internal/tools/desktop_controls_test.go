package tools

import (
	"context"
	"image"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
)

func (d *fieldDesktop) PressControl(_ context.Context, w computer.Window, c computer.Control) (string, error) {
	if c.Role != "button" {
		return "", computer.ErrNoPress
	}
	d.pressed = true
	d.events = append(d.events, "press "+c.Name)
	return "invoke", nil
}

func listArgs(actions ...any) map[string]any {
	args := v2Args(actions...)
	args["observe"] = map[string]any{"mode": "controls"}
	return args
}

func TestAListInsteadOfAPicture(t *testing.T) {
	d := newFieldDesktop("")
	d.more = []computer.Control{
		{ID: "t", Role: "text", Name: "Write a  new\nmessage", Bounds: image.Rect(400, 480, 700, 500)},
		{ID: "o", Role: "text", Name: "Open", Bounds: d.part("button").Bounds.Inset(4)}, // the words on the button
		{ID: "h", Role: "button", Name: "Far below", Hidden: true, Bounds: image.Rect(400, 5000, 500, 5030)},
		{ID: "n", Role: "button", Bounds: image.Rect(700, 300, 720, 320)}, // says nothing
	}
	v := d.runtime()
	response, state, _ := runV2(t, v, listArgs(map[string]any{"type": "wait_for", "condition": map[string]any{"window_in_scope": true}}))
	const want = "1 edit To\n2 edit Subject\n3 button Open\n- Write a new message"
	if state["status"] != "ready" || state["controls"] != want || state["observation"] != nil {
		t.Fatalf("%v\n%v", state["controls"], state)
	}
	for _, block := range response["content"].([]any) {
		if block.(map[string]any)["type"] == "image" {
			t.Fatal("a picture came too")
		}
	}

	// The numbers work in the next call, for a field, a click and a press.
	number := func(kind string, n int) map[string]any { return map[string]any{"type": kind, "control": n} }
	_, state, receipts := runV2(t, v, listArgs(number("click", 1), write("Ann"), number("click", 2), write("Lunch"), number("press", 3)))
	if state["status"] != "ready" || d.a != "Ann" || d.b != "Lunch" || !d.pressed || receipts[4]["pressed"] != "invoke" || state["controls"] != want {
		t.Fatalf("a=%q b=%q %v %v", d.a, d.b, state, receipts[4])
	}
	if d.events[len(d.events)-1] != "press Open" {
		t.Fatalf("the press used the pointer: %v", d.events)
	}
}

func TestANumberNeverMeansAnotherControl(t *testing.T) {
	d := newFieldDesktop("")
	d.more = []computer.Control{{ID: "del", Role: "button", Name: "Delete", Bounds: image.Rect(700, 300, 800, 340)}}
	v := d.runtime()
	click4 := map[string]any{"type": "click", "control": 4}
	if _, state, _ := runV2(t, v, v2Args(click4)); state["code"] != "CONTROL_GONE" || len(d.events) != 0 {
		t.Fatalf("a number without a list: %v %v", state, d.events)
	}
	if _, state, _ := runV2(t, v, listArgs(map[string]any{"type": "observe", "mode": "controls"})); !strings.Contains(state["controls"].(string), "4 button Delete") {
		t.Fatal(state["controls"])
	}
	d.more[0].ID, d.more[0].Name = "arch", "Archive" // the page changed
	_, state, receipts := runV2(t, v, v2Args(click4))
	message, _ := receipts[0]["message"].(string)
	if state["code"] != "CONTROL_GONE" || state["status"] != "blocked" || len(d.events) != 0 || !strings.Contains(message, `4 button "Archive"`) {
		t.Fatalf("%v %v %q", state, d.events, message)
	}
	// The error brought a new list.
	if _, state, _ := runV2(t, v, v2Args(map[string]any{"type": "click", "control": 3})); state["status"] != "ready" || !d.pressed {
		t.Fatalf("%v", state)
	}
	if _, state, _ := runV2(t, v, v2Args(map[string]any{"type": "press", "text": "Subject"})); state["code"] != "NO_PRESS_ACTION" {
		t.Fatalf("a field has nothing to press: %v", state)
	}
}

func TestControlArguments(t *testing.T) {
	for _, bad := range []map[string]any{
		{"type": "press"}, {"type": "press", "x": 1, "y": 2}, {"type": "click", "control": 0}, {"type": "click", "control": listedControls + 1},
		{"type": "click", "control": 1, "text": "Save"}, {"type": "click", "control": 1, "x": 1, "y": 2}, {"type": "move", "control": 1},
	} {
		if validateV2Action(bad) == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
	for _, good := range []map[string]any{
		{"type": "press", "text": "Save"}, {"type": "press", "control": 3, "timeout_ms": 500}, {"type": "click", "control": 3, "count": 2}, {"type": "observe", "mode": "controls"},
	} {
		if err := validateV2Action(good); err != nil {
			t.Errorf("%v: %v", good, err)
		}
	}
}
