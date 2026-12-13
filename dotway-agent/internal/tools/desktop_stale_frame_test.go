package tools

import (
	"image"
	"image/color"
	"strings"
	"testing"
)

// repaintOnType makes the fixture behave like a live window: every typed
// segment changes the captured pixels.
func repaintOnType(f *v2Fixture) {
	f.frames = func(int) image.Image {
		img := image.NewRGBA(image.Rect(0, 0, 600, 400))
		shade := uint8(40 + 20*f.types)
		for y := 0; y < 400; y++ {
			for x := 0; x < 600; x++ {
				img.SetRGBA(x, y, color.RGBA{shade, shade, shade, 255})
			}
		}
		return img
	}
}

// T1324: Excel's grid captured with PrintWindow stayed identical after text
// was typed (stale surface). The batch must say so instead of reading as a
// quiet success, and must not mark the input as unsent.
func TestDesktopUseV2FlagsFrameUnchangedAfterTyping(t *testing.T) {
	f := newV2Fixture()
	f.window.RootOwnerID = f.window.WindowID
	v := &visionRuntime{backend: f}
	_, state, receipts := runV2(t, v, typingBatch(map[string]any{"type": "type", "text": "AAAA\tBBBB", "tab": "key", "commit": "enter"}))
	if state["status"] != "ready" || receipts[0]["input_dispatched"] != true {
		t.Fatalf("typing must still count as dispatched: %#v", state)
	}
	if receipts[0]["frame_unchanged_after_input"] != true {
		t.Fatalf("stale frame not flagged: %#v", receipts[0])
	}
	if s, _ := state["summary"].(string); !strings.Contains(s, "frame unchanged after typing") || !strings.Contains(s, "do not retype") {
		t.Fatalf("summary = %q", s)
	}
}

func TestDesktopUseV2NoStaleFlagWhenFrameChangesOrNoTyping(t *testing.T) {
	f := newV2Fixture()
	f.window.RootOwnerID = f.window.WindowID
	repaintOnType(f)
	v := &visionRuntime{backend: f}
	_, state, receipts := runV2(t, v, typingBatch(map[string]any{"type": "type", "text": "AAAA", "commit": "enter"}))
	if receipts[0]["frame_unchanged_after_input"] != nil || strings.Contains(state["summary"].(string), "unchanged") {
		t.Fatalf("live repaint flagged as stale: %#v", state)
	}
	g := newV2Fixture()
	g.window.RootOwnerID = g.window.WindowID
	_, state, receipts = runV2(t, &visionRuntime{backend: g}, typingBatch(map[string]any{"type": "key", "keys": "escape"}))
	if receipts[0]["frame_unchanged_after_input"] != nil || strings.Contains(state["summary"].(string), "unchanged") {
		t.Fatalf("a key that may change nothing was flagged: %#v", state)
	}
}
