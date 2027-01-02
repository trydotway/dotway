package tools

import (
	"context"
	"errors"
	"slices"
	"testing"

	"dotway.dev/agent/internal/computer"
)

// The Linux backend knows controls, for X11. On this desktop they are not used.
type portalListingBackend struct{ portalBackend }

func (portalListingBackend) Controls(context.Context, computer.Window) ([]computer.Control, error) {
	return nil, errors.New("not here")
}
func (portalListingBackend) ControlsNamed(context.Context, computer.Window, string) ([]computer.Control, error) {
	return nil, errors.New("not here")
}
func (portalListingBackend) PressControl(context.Context, computer.Window, computer.Control) (string, error) {
	return "", errors.New("not here")
}

// The steps as desktop_lines.go of the Gateway makes them from short lines.
func TestPortalUseAsTheGatewaySendsIt(t *testing.T) {
	s := newPortalStage(t)
	s.v.backend = portalListingBackend{portalBackend{s: s}}
	s.grant(portalBoth)
	onlyLook := map[string]any{"type": "wait_for", "condition": map[string]any{"window_in_scope": true}}
	for _, observe := range []map[string]any{{"mode": "controls"}, {"mode": "window", "controls": true}} {
		state, err := s.useArgs(s.ctx, map[string]any{"contract": 2.0, "actions": []any{onlyLook}, "observe": observe})
		if err != nil || state["status"] != "ready" || state["image_width"] != 640 || state["controls_error"] != "UNAVAILABLE" || state["coordinate_space"] == nil {
			t.Fatalf("%v: %v %v", observe, state, err)
		}
	}
	// click 200 200 · type "abc" enter · look picture: places of the picture
	state, err := s.useArgs(s.ctx, map[string]any{"contract": 2.0, "observe": map[string]any{"mode": "window", "controls": true}, "actions": []any{
		map[string]any{"type": "click", "x": 200.0, "y": 200.0, "space": "image"},
		map[string]any{"type": "type", "text": "abc", "commit": "enter"},
		map[string]any{"type": "scroll", "x": 200.0, "y": 200.0, "space": "image", "dy": -5.0},
	}})
	if err != nil || state["status"] != "ready" {
		t.Fatalf("%v %v", state, err)
	}
	got := s.events()
	want := []string{"through true", "move 400,300", "left true", "left false", "through false", "type abc", "key enter", "through true", "move 400,300", "scroll 0,-5", "through false"}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	// look 10 10 110 60
	state, err = s.useArgs(s.ctx, map[string]any{"contract": 2.0, "observe": map[string]any{"mode": "none"}, "actions": []any{
		map[string]any{"type": "observe", "mode": "region", "space": "image", "region": map[string]any{"x": 10.0, "y": 10.0, "width": 100.0, "height": 50.0}},
	}})
	if err != nil || state["status"] != "ready" || state["image_width"] != 100 || state["image_height"] != 50 {
		t.Fatalf("%v %v", state, err)
	}
	// What the other lines become is refused with another way named.
	for _, action := range []map[string]any{
		{"type": "activate", "app": "Chrome"}, {"type": "click", "text": "Save"}, {"type": "click", "control": 7.0}, {"type": "press", "text": "Save"},
		{"type": "list_windows"}, {"type": "background", "title": "x"}, {"type": "move_window", "display": 2.0},
		{"type": "wait_for", "condition": map[string]any{"text_visible": "x"}}, {"type": "verify", "condition": map[string]any{"title_contains": "x"}},
		{"type": "observe", "mode": "region", "text": "Save"},
	} {
		_, err := s.useArgs(s.ctx, map[string]any{"contract": 2.0, "actions": []any{action}, "observe": map[string]any{"mode": "controls"}})
		if err == nil {
			t.Errorf("%v went through", action)
		} else {
			t.Logf("%v: %v", action["type"], err)
		}
	}
	s.silent()
}
