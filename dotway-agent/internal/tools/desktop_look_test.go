package tools

import (
	"context"
	"image"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
)

// seenDesktop is a fieldDesktop that can be photographed within its window.
type seenDesktop struct{ *fieldDesktop }

func (d seenDesktop) CaptureScoped(ctx context.Context, r image.Rectangle, _ func(computer.Window) bool) (image.Image, error) {
	return d.CaptureNative(ctx, &r)
}

func seen(d *fieldDesktop) *visionRuntime {
	v := d.runtime()
	v.backend = seenDesktop{d}
	return v
}

func pictures(response map[string]any) (n int) {
	for _, block := range response["content"].([]any) {
		if block.(map[string]any)["type"] == "image" {
			n++
		}
	}
	return n
}

func lookArgs(observe map[string]any, actions ...any) map[string]any {
	args := v2Args(actions...)
	args["observe"] = observe
	return args
}

var inScope = map[string]any{"type": "wait_for", "condition": map[string]any{"window_in_scope": true}}

func TestAPictureBringsTheList(t *testing.T) {
	d := newFieldDesktop("")
	v := seen(d)
	response, state, _ := runV2(t, v, lookArgs(map[string]any{"mode": "window", "controls": true}, inScope))
	const want = "1 edit To\n2 edit Subject\n3 button Open"
	if state["status"] != "ready" || state["controls"] != want || state["coordinate_space"] == nil || pictures(response) != 1 {
		t.Fatalf("%d pictures, %v", pictures(response), state)
	}
	if _, state, _ = runV2(t, v, v2Args(map[string]any{"type": "click", "control": 3})); state["status"] != "ready" || !d.pressed {
		t.Fatalf("the number of a picture's list does not work: %v", state)
	}
	// As a step, with a list at the end: neither replaces the other.
	response, state, _ = runV2(t, v, listArgs(map[string]any{"type": "observe", "mode": "window"}))
	if pictures(response) != 1 || state["controls"] != want {
		t.Fatalf("%d pictures, %v", pictures(response), state)
	}
	// What was seen before an input is no answer after it.
	response, state, _ = runV2(t, v, listArgs(map[string]any{"type": "observe", "mode": "window", "controls": true}, map[string]any{"type": "click", "control": 1}))
	if pictures(response) != 0 || state["controls"] != want {
		t.Fatalf("%d pictures, %v", pictures(response), state)
	}
}

func TestAPictureComesWithoutAListToo(t *testing.T) {
	v, f, grants := newScopedFixture() // names no controls
	f.window = shellWindow("mspaint.exe", "A drawing", "b")
	f.window.Bounds = computer.Bounds{X: 100, Y: 100, Width: 800, Height: 600}
	grants.granted[f.window.ScopeID] = true
	response, state, _ := runV2(t, v, lookArgs(map[string]any{"mode": "window", "controls": true}, inScope))
	if state["status"] != "ready" || pictures(response) != 1 || state["controls"] != nil || state["controls_error"] != "UNAVAILABLE" {
		t.Fatalf("%d pictures, %v", pictures(response), state)
	}
}

func TestLookAtAPart(t *testing.T) {
	d := newFieldDesktop("")
	v := seen(d)
	part := func(extra map[string]any) map[string]any {
		extra["type"], extra["mode"] = "observe", "region"
		return extra
	}
	none := map[string]any{"mode": "none"}
	screen := func(state map[string]any) image.Rectangle {
		s, _ := state["coordinate_space"].(map[string]any)
		if s == nil {
			t.Fatalf("no picture: %v", state)
		}
		at := image.Pt(s["origin_x"].(int), s["origin_y"].(int))
		return image.Rectangle{Min: at, Max: at.Add(image.Pt(s["screen_width"].(int), s["screen_height"].(int)))}
	}
	button := d.part("button").Bounds
	_, state, _ := runV2(t, v, lookArgs(none, part(map[string]any{"text": "Open"})))
	if got := screen(state); !button.In(got) || got.Dx() < button.Dx()+partMargin {
		t.Fatalf("%v around %v", got, button)
	}
	runV2(t, v, listArgs(inScope))
	if _, state, _ = runV2(t, v, lookArgs(none, part(map[string]any{"control": 3}))); !button.In(screen(state)) {
		t.Fatalf("%v around %v", screen(state), button)
	}
	if _, state, _ = runV2(t, v, lookArgs(none, part(map[string]any{"control": 9}))); state["code"] != "CONTROL_GONE" {
		t.Fatalf("a number that is not in the list: %v", state)
	}

	// Two corners in the last picture, whatever its size is.
	_, state, _ = runV2(t, v, lookArgs(map[string]any{"mode": "window", "max_edge": 400}, inScope))
	s := state["coordinate_space"].(map[string]any)
	whole := screen(state)
	w, h := s["image_width"].(int), s["image_height"].(int)
	corner := part(map[string]any{"space": "image", "region": map[string]any{"x": w / 2, "y": h / 2, "width": w - w/2, "height": h - h/2}})
	if _, state, _ = runV2(t, v, lookArgs(none, corner)); !screen(state).In(whole) || abs(screen(state).Dx()-whole.Dx()/2) > 4 || abs(screen(state).Max.Y-whole.Max.Y) > 4 {
		t.Fatalf("%v is not the lower right quarter of %v", screen(state), whole)
	}
	outside := part(map[string]any{"space": "image", "region": map[string]any{"x": 0, "y": 0, "width": 5000, "height": 5000}})
	if _, state, _ = runV2(t, v, lookArgs(none, outside)); state["status"] != "blocked" {
		t.Fatalf("a place outside the picture: %v", state)
	}
}

func TestLookArguments(t *testing.T) {
	region := map[string]any{"x": 1, "y": 2, "width": 3, "height": 4}
	for _, bad := range []map[string]any{
		{"mode": "region"}, {"mode": "region", "control": 0}, {"mode": "region", "control": 1, "text": "a"}, {"mode": "region", "text": ""},
		{"mode": "region", "region": region, "text": "a"}, {"mode": "window", "control": 1}, {"mode": "window", "space": "image"},
		{"mode": "window", "controls": "yes"}, {"mode": "region", "region": region, "space": "moon"},
	} {
		if _, err := parseObserve(bad); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
	for _, good := range []map[string]any{
		{"mode": "region", "region": region}, {"mode": "region", "region": region, "space": "image", "controls": true},
		{"mode": "region", "control": 120}, {"mode": "region", "text": "Total"}, {"controls": true}, {"mode": "none", "controls": true},
	} {
		if _, err := parseObserve(good); err != nil {
			t.Errorf("%v: %v", good, err)
		}
	}
}

// BBC News on a Windows computer, 2026-12-29: the links around an article with a picture
// had labels of more than 256 bytes and were not in the list at all.
func TestTheListNamesArticlesByTheirHeadline(t *testing.T) {
	box := image.Rect(100, 100, 500, 600)
	headline, summary := "Trump says he will not sign bill that puts tight limits on AI chip exports", strings.TrimSpace(strings.Repeat("He would still allow it to move forward. ", 6))
	all := []computer.Control{
		{ID: "page", Role: "document", Name: "BBC", Bounds: image.Rect(0, 0, 1000, 1000)},
		{ID: "l", Role: "link", Name: "Donald Trump speaks at a podium in the East Room of the White House, in front of two flags " + headline + " " + summary, Bounds: box},
		{ID: "h", Role: "text", Name: headline, Bounds: image.Rect(110, 300, 490, 340)},
		{ID: "s", Role: "text", Name: summary, Bounds: image.Rect(110, 350, 490, 500)},
		{ID: "p", Role: "text", Name: summary, Bounds: image.Rect(600, 350, 900, 500)},
	}
	lines, numbered := listable(all)
	if len(lines) != 2 || !numbered[0] || numbered[1] || !strings.HasPrefix(lines[0].label, headline) || lines[0].raw.Name != all[1].Name {
		t.Fatalf("%v %v", lines, numbered)
	}
	if got := wordsOn(computer.Control{Name: "Save", Bounds: box}, all); got != "Save" {
		t.Errorf("a short label became %q", got)
	}
	if len(summary) <= 160 || !strings.HasSuffix(oneLine(lines[1].label, listedText), "forward.") {
		t.Errorf("a paragraph was cut: %q", oneLine(lines[1].label, listedText))
	}
}

func TestAPageThatIsNotReadyIsReadAgain(t *testing.T) {
	page := computer.Control{ID: "page", Role: "document", Name: "News", Bounds: image.Rect(0, 100, 1000, 1000)}
	tab := computer.Control{ID: "tab", Role: "button", Name: "Close tab", Bounds: image.Rect(10, 10, 30, 30)}
	story := computer.Control{ID: "a", Role: "link", Name: "Story", Bounds: image.Rect(10, 200, 200, 230)}
	for _, test := range []struct {
		process string
		all     []computer.Control
		missing bool
	}{
		{"msedge.exe", []computer.Control{tab}, true},
		{"msedge.exe", []computer.Control{tab, page}, true},
		{"msedge.exe", []computer.Control{tab, page, story}, false},
		{"notepad.exe", []computer.Control{tab}, false},
	} {
		if pageMissing(test.process, test.all) != test.missing {
			t.Errorf("%s %v", test.process, test.all)
		}
	}
	d := newFieldDesktop("")
	d.more = []computer.Control{{ID: "page", Role: "document", Name: "News", Bounds: image.Rect(1, 1, 3, 3)}} // stays empty
	if _, state, _ := runV2(t, d.runtime(), listArgs(inScope)); state["status"] != "ready" || !strings.Contains(state["controls"].(string), "button Open") {
		t.Fatalf("a page that stays empty blocks the list: %v", state)
	}
}
