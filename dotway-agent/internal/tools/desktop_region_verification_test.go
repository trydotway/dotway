package tools

import (
	"image"
	"image/color"
	"testing"
)

func fixtureRegion(x, y, width, height int) map[string]any {
	return map[string]any{"x": x, "y": y, "width": width, "height": height}
}

func TestDesktopRegionVerifyRejectsOutsideBeforeInput(t *testing.T) {
	f := newV2Fixture()
	v := &visionRuntime{backend: f}
	args := v2Args(map[string]any{"type": "key", "keys": "enter", "verify": map[string]any{
		"region_changed": map[string]any{"rect": fixtureRegion(700, 2, 20, 20)},
	}})
	_, state, receipts := runV2(t, v, args)
	if state["code"] != "TARGET_OUTSIDE_WINDOW" || receipts[0]["effect_dispatched"] != false || f.keys != 0 {
		t.Fatalf("out-of-scope verification dispatched input: %#v", state)
	}
}

func TestDesktopRegionWaitAndInlineVerify(t *testing.T) {
	f := newV2Fixture()
	v := &visionRuntime{backend: f}
	candidate := uint8(20)
	f.frames = func(int) image.Image { return solid(candidate) }
	f.onKey = func() { candidate = 230 }
	rect := map[string]any{"rect": fixtureRegion(5, 5, 20, 20)}
	_, state, receipts := runV2(t, v, v2Args(map[string]any{
		"type": "key", "keys": "enter", "verify": map[string]any{"region_changed": rect},
	}))
	if state["verified"] != 1 || receipts[0]["effect_dispatched"] != true {
		t.Fatalf("masked region verify did not detect the change: %#v", state)
	}
	f.frames = func(n int) image.Image {
		if n == 1 {
			return solid(50)
		}
		return solid(100)
	}
	f.frameCount = 0
	_, state, _ = runV2(t, v, v2Args(map[string]any{
		"type": "wait_for", "timeout_ms": 400, "condition": map[string]any{"region_change": rect},
	}))
	if state["status"] != "ready" {
		t.Fatalf("region wait did not detect the change: %#v", state)
	}
}

func TestDesktopImageHashVerifyUsesOwnedFrame(t *testing.T) {
	f := newV2Fixture()
	v := &visionRuntime{backend: f}
	candidate := uint8(20)
	f.frames = func(int) image.Image { return solid(candidate) }
	_, state, _ := runV2(t, v, v2Args(map[string]any{"type": "observe", "mode": "window"}))
	hash := state["observation"].(map[string]any)["hash"]
	candidate = 220
	_, state, _ = runV2(t, v, v2Args(map[string]any{"type": "verify", "condition": map[string]any{
		"image_hash_differs": map[string]any{"hash": hash},
	}}))
	if state["verified"] != 1 {
		t.Fatalf("image verify did not detect the change: %#v", state)
	}
	_, state, _ = runV2(t, v, v2Args(map[string]any{"type": "verify", "condition": map[string]any{
		"image_hash_differs": map[string]any{"hash": "1234567890abcdef"},
	}}))
	if state["code"] != "VERIFY_FAILED" {
		t.Fatalf("unobserved hash could prove a change: %#v", state)
	}
}

func TestDesktopDeltaIsCroppedToMaskedDamage(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	changed := false
	f.onKey = func() { changed = true }
	f.frames = func(int) image.Image {
		img := solid(10).(*image.RGBA)
		if changed {
			for y := 8; y < 16; y++ {
				for x := 20; x < 32; x++ {
					img.SetRGBA(x, y, color.RGBA{R: 250, G: 250, B: 250, A: 255})
				}
			}
		}
		return img
	}
	args := v2Args(map[string]any{"type": "key", "keys": "enter"})
	args["settle"] = fastSettle
	args["observe"] = map[string]any{"mode": "delta"}
	_, state, receipts := runV2(t, v, args)
	obs, _ := state["observation"].(map[string]any)
	settle := receipts[0]["settle"].(map[string]any)
	space, _ := obs["coordinate_space"].(map[string]any)
	width, _ := space["screen_width"].(int)
	if obs["mode"] != "delta" || settle["changed_rect"] == nil || width >= f.window.Width || width <= 0 || f.captures != 0 || f.masked < 3 {
		t.Fatalf("delta was not localized: %#v", state)
	}
}
