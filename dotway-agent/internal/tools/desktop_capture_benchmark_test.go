package tools

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"slices"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

func TestDesktopImageCoordinatesStayInsideFractionalScreenBounds(t *testing.T) {
	rect := image.Rect(-10, -2, -9, -1)
	space := newCoordinateSpace(rect, 4, 4, 1)
	if point, ok := space.toScreen(image.Pt(3, 3)); !ok || !point.In(rect) {
		t.Fatalf("last image pixel mapped outside its screen bounds: %v, %v", point, ok)
	}
}

func TestDesktopAreaResizeReusesOnlyTheOverlappingSourceRow(t *testing.T) {
	input := image.NewRGBA(image.Rect(4, 7, 7, 12))
	for y, r := range []uint8{0, 60, 120, 180, 240} {
		for x := range 3 {
			input.SetRGBA(4+x, 7+y, color.RGBA{R: r, G: uint8(x * 60), B: 25, A: 255})
		}
	}
	pixels := resizeArea(input, 2, 3)
	for y, red := range []uint8{24, 120, 216} {
		for x, green := range []uint8{20, 100} {
			if got := pixels.RGBAAt(x, y); got != (color.RGBA{R: red, G: green, B: 25, A: 255}) {
				t.Errorf("pixel %d,%d = %v, want red=%d green=%d", x, y, got, red, green)
			}
		}
	}
}

func largeSyntheticDesktopCapture() (*visionRuntime, map[string]any) {
	v, f, grants := newScopedFixture()
	f.window.Bounds = computer.Bounds{Width: 2560, Height: 1440}
	f.displays = []computer.Display{{ID: "synthetic", Bounds: f.window.Bounds}}
	grants.granted[f.window.ScopeID] = true
	pixels := image.NewRGBA(image.Rect(0, 0, 2560, 1440))
	for y := range 1440 {
		for x := range 2560 {
			pixels.SetRGBA(x, y, color.RGBA{
				R: uint8(x/8)%160 + 30, G: uint8(y/8)%140 + 40, B: 90, A: 255,
			})
		}
	}
	f.frames = func(int) image.Image { return pixels }
	return v, v2Args(map[string]any{"type": "observe", "mode": "window"})
}

func TestDesktopScopedSyntheticJPEGObservationBudget(t *testing.T) {
	v, args := largeSyntheticDesktopCapture()
	response, state, _ := runV2(t, v, args)
	if state["status"] != "ready" || state["image_width"] != 1000 || state["image_height"] != 563 ||
		state["effect_dispatched"] != false {
		t.Fatalf("unexpected observation: %#v", state)
	}
	block := response["content"].([]any)[0].(map[string]any)
	if block["type"] != "image" || block["mimeType"] != "image/jpeg" {
		t.Fatalf("expected a JPEG observation (type=%v, mime=%v)", block["type"], block["mimeType"])
	}
	encoded, err := base64.StdEncoding.DecodeString(block["data"].(string))
	if err != nil {
		t.Fatal(err)
	}
	const budget = 120_000 // FR-084 default 1000 px frame
	if len(encoded) == 0 || len(encoded) > budget {
		t.Fatalf("JPEG size = %d bytes, want 1–%d", len(encoded), budget)
	}
	frame, err := jpeg.DecodeConfig(bytes.NewReader(encoded))
	if err != nil || frame.Width != 1000 || frame.Height != 563 {
		t.Fatalf("invalid JPEG dimensions %d×%d: %v", frame.Width, frame.Height, err)
	}
	t.Logf("synthetic window JPEG: %d×%d, %d bytes", frame.Width, frame.Height, len(encoded))
}

func BenchmarkDesktopScopedSyntheticCaptureEncode(b *testing.B) {
	v, args := largeSyntheticDesktopCapture()
	var samples []time.Duration
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		started := time.Now()
		result, err := v.desktopUse(b.Context(), args)
		samples = append(samples, time.Since(started))
		if err != nil || result.(map[string]any)["isError"] == true {
			b.Fatalf("synthetic capture failed: %v", err)
		}
	}
	b.StopTimer()
	slices.Sort(samples)
	b.ReportMetric(float64(samples[len(samples)/2].Microseconds())/1000, "p50-ms")
}

func BenchmarkDesktopScopedSyntheticActionSettle(b *testing.B) {
	v, f, grants := newScopedFixture()
	f.window.Bounds = computer.Bounds{Width: 64, Height: 36}
	f.hit = f.window
	f.displays[0].Bounds = f.window.Bounds
	grants.granted[f.window.ScopeID] = true

	// The fixture changes pixels immediately after each synthetic click.
	frames := []image.Image{solid(30), solid(160)}
	f.frames = func(int) image.Image { return frames[f.clicks%len(frames)] }
	args := v2Args(map[string]any{"type": "click", "x": 10, "y": 10})
	delete(args, "settle") // Exercise normal contract-2 defaults.

	samples := make([]time.Duration, b.N)
	b.ResetTimer()
	for i := range b.N {
		start := time.Now()
		raw, err := v.desktopUse(b.Context(), args)
		samples[i] = time.Since(start)
		if err != nil {
			b.Fatal(err)
		}
		response := raw.(map[string]any)
		receipts := response["structuredContent"].(map[string]any)["receipts"].([]map[string]any)
		if response["isError"] == true || len(receipts) != 1 || f.clicks != i+1 {
			b.Fatalf("expected one scoped click, got %d clicks and %v", f.clicks, receipts)
		}
		receipt := receipts[0]
		settled, _ := receipt["settle"].(map[string]any)
		if receipt["phase"] != phaseSettled || receipt["input_dispatched"] != true ||
			settled["settled"] != true || settled["changed"] != true {
			b.Fatalf("click did not settle a change: %v", receipt)
		}
	}
	b.StopTimer()
	slices.Sort(samples)
	b.ReportMetric(float64(samples[(len(samples)-1)/2])/float64(time.Millisecond), "p50-ms")
	b.ReportMetric(float64(samples[(95*len(samples)+99)/100-1])/float64(time.Millisecond), "p95-ms")
}

// Match the declared byte budget against the actual wire image, including
// JPEG/PNG lengths requiring one or two Base64 padding characters.
func TestDesktopUseV2ImageByteCountMatchesWirePayload(t *testing.T) {
	for _, format := range []string{"jpeg", "png"} {
		for width := 128; width <= 136; width++ {
			v, f, g := newScopedFixture()
			g.granted[f.window.ScopeID] = true
			args := v2Args(map[string]any{"type": "observe", "mode": "region", "region": map[string]any{"x": 40, "y": 30, "width": width, "height": 91}, "format": format, "max_edge": 256})
			response, state, _ := runV2(t, v, args)
			block := response["content"].([]any)[0].(map[string]any)
			raw, err := base64.StdEncoding.DecodeString(block["data"].(string))
			if err != nil {
				t.Fatal(err)
			}
			obs := state["observation"].(map[string]any)
			if got := obs["bytes"]; got != len(raw) {
				t.Errorf("%s width=%d bytes=%v want actual payload=%d", format, width, got, len(raw))
			}
		}
	}
}
