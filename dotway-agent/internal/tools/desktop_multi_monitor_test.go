package tools

import (
	"image"
	"testing"

	"dotway.dev/agent/internal/computer"
)

func TestDesktopScaledPointerAcrossStaggeredMonitors(t *testing.T) {
	v, f, grants := newScopedFixture()
	f.window.Bounds = computer.Bounds{X: -300, Y: -120, Width: 600, Height: 480}
	f.hit = f.window
	grants.granted[f.window.ScopeID] = true
	f.displays = []computer.Display{
		{ID: "synthetic-150-percent", Bounds: computer.Bounds{X: -1600, Y: -150, Width: 1600, Height: 900}},
		{ID: "synthetic-100-percent", Bounds: computer.Bounds{X: 0, Y: 0, Width: 1920, Height: 1080}},
	}
	for _, sample := range []struct {
		name   string
		pixel  image.Point
		want   image.Point
		denied bool
	}{
		{"negative origin", image.Pt(100, 20), image.Pt(-150, -90), false},
		{"display seam", image.Pt(200, 80), image.Pt(0, 0), false},
		{"right display", image.Pt(300, 160), image.Pt(150, 120), false},
		{"gap above right display", image.Pt(300, 20), image.Pt(150, -90), true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			_, state, _ := runV2(t, v, v2Args(map[string]any{
				"type": "observe", "mode": "window", "format": "png", "max_edge": 400,
			}))
			observation, ok := state["observation"].(map[string]any)
			if !ok {
				t.Fatalf("scoped capture failed: %#v", state)
			}
			space := observation["coordinate_space"].(map[string]any)
			if space["origin_x"] != -300 || space["origin_y"] != -120 ||
				space["scale_x"] != 1.5 || space["scale_y"] != 1.5 {
				t.Fatalf("incorrect combined mapping: %v", space)
			}
			beforeHits, beforeClicks := len(f.hitPoints), f.clicks
			_, state, receipts := runV2(t, v, v2Args(map[string]any{
				"type": "click", "x": sample.pixel.X, "y": sample.pixel.Y, "space": "image",
			}))
			if sample.denied {
				if state["code"] != "TARGET_OUTSIDE_WINDOW" || receipts[0]["effect_dispatched"] != false ||
					len(f.hitPoints) != beforeHits || f.clicks != beforeClicks {
					t.Fatalf("monitor gap reached native hit testing or input: %v", state)
				}
				return
			}
			if state["status"] != "ready" || len(f.hitPoints) != beforeHits+1 ||
				f.hitPoints[beforeHits] != sample.want || f.clicks != beforeClicks+1 {
				t.Fatalf("mapped pointer route: state=%v; hit points=%v", state, f.hitPoints)
			}
		})
	}
	observe := v2Args(map[string]any{"type": "observe", "mode": "window", "format": "png", "max_edge": 400})
	_, state, _ := runV2(t, v, observe)
	if state["observation"] == nil {
		t.Fatalf("missing frame before display removal: %v", state)
	}
	// The frame still contains the right monitor, but input must use the
	// current topology before calling the native hit test.
	f.displays = f.displays[:1]
	beforeHits, beforeClicks := len(f.hitPoints), f.clicks
	_, state, receipts := runV2(t, v, v2Args(map[string]any{
		"type": "click", "space": "image", "x": 300, "y": 160,
	}))
	if state["code"] != "TARGET_OUTSIDE_WINDOW" || receipts[0]["effect_dispatched"] != false ||
		len(f.hitPoints) != beforeHits || f.clicks != beforeClicks {
		t.Fatalf("old frame sent input to removed monitor: %v", state)
	}

	_, state, _ = runV2(t, v, observe)
	observation, ok := state["observation"].(map[string]any)
	if !ok {
		t.Fatalf("missing frame after display removal: %v", state)
	}
	space := observation["coordinate_space"].(map[string]any)
	if space["origin_x"] != -300 || space["screen_width"] != 300 ||
		space["scale_x"] != 1.2 || space["scale_y"] != 1.2 {
		t.Fatalf("fresh frame did not clip to the remaining monitor: %v", space)
	}
	_, state, _ = runV2(t, v, v2Args(map[string]any{
		"type": "click", "space": "image", "x": 125, "y": 100,
	}))
	if state["status"] != "ready" || f.clicks != beforeClicks+1 ||
		len(f.hitPoints) != beforeHits+1 || f.hitPoints[beforeHits] != image.Pt(-150, 0) {
		t.Fatalf("remaining monitor did not accept fresh-frame input: %v; hit points %v", state, f.hitPoints)
	}

	f.displays = nil
	_, state, receipts = runV2(t, v, v2Args(map[string]any{"type": "click", "x": 0, "y": 0}))
	if state["code"] != "UNAVAILABLE" || receipts[0]["effect_dispatched"] != false {
		t.Fatalf("input proceeded without display geometry: %v", state)
	}
}
