package tools

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

type roiBudgetFixture struct {
	desktop *image.RGBA
}

func (f *roiBudgetFixture) CheckCaptureSession(context.Context) error { return nil }
func (f *roiBudgetFixture) Capture(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	if region == nil {
		computer.ReportCapture(ctx, computer.CaptureReport{Area: f.desktop.Bounds().Dx() * f.desktop.Bounds().Dy()})
		return f.desktop, nil
	}
	source := region.Intersect(f.desktop.Bounds())
	computer.ReportCapture(ctx, computer.CaptureReport{Area: source.Dx() * source.Dy()})
	out := image.NewRGBA(image.Rect(0, 0, source.Dx(), source.Dy()))
	draw.Draw(out, out.Bounds(), f.desktop, source.Min, draw.Src)
	return out, nil
}
func (f *roiBudgetFixture) ActiveWindow(context.Context) (computer.Window, error) {
	return computer.Window{Title: "ROI fixture", Bounds: computer.Bounds{Width: f.desktop.Bounds().Dx(), Height: f.desktop.Bounds().Dy()}}, nil
}
func (f *roiBudgetFixture) Displays(context.Context) ([]computer.Display, error) {
	return []computer.Display{{ID: "fixture", Primary: true, Bounds: computer.Bounds{Width: f.desktop.Bounds().Dx(), Height: f.desktop.Bounds().Dy()}}}, nil
}
func (*roiBudgetFixture) Click(context.Context, image.Point, string, bool) error { return nil }
func (*roiBudgetFixture) Type(context.Context, string, time.Duration) error      { return nil }
func (*roiBudgetFixture) ReadClipboard(context.Context) (string, error)          { return "", nil }
func (*roiBudgetFixture) WriteClipboard(context.Context, string) error           { return nil }

func TestSpec009RegionCaptureMeetsVisionPixelAndByteBudget(t *testing.T) {
	const desktopWidth, desktopHeight = 1280, 800
	desktop := image.NewRGBA(image.Rect(0, 0, desktopWidth, desktopHeight))
	// Deterministic high-entropy pixels ensure this gate measures ROI/encoding
	// reduction rather than passing because a blank fixture compresses well.
	var state uint32 = 0x9e3779b9
	for y := 0; y < desktopHeight; y++ {
		for x := 0; x < desktopWidth; x++ {
			state ^= state << 13
			state ^= state >> 17
			state ^= state << 5
			desktop.SetRGBA(x, y, color.RGBA{R: byte(state), G: byte(state >> 8), B: byte(state >> 16), A: 0xff})
		}
	}

	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err = registerVisionBackend(registry, &roiBudgetFixture{desktop: desktop}); err != nil {
		t.Fatal(err)
	}
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{
		Actor: "spec009-roi", DeviceID: "synthetic-device", ComputerUse: true,
	})
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		result, callErr := registry.Call(ctx, name, args)
		if callErr != nil {
			t.Fatalf("%s: %v", name, callErr)
		}
		return result.(map[string]any)["structuredContent"].(map[string]any)
	}

	full := call("screen.capture", nil)
	roiX, roiY, roiWidth, roiHeight := 740, 120, 300, 300
	optimized := call("screen.capture_region", map[string]any{
		"x": roiX, "y": roiY, "width": roiWidth, "height": roiHeight,
		"format": "jpeg", "max_edge": 240,
	})

	pixelRatio := float64(roiWidth*roiHeight) / float64(desktopWidth*desktopHeight)
	if pixelRatio > 0.10 {
		t.Fatalf("ROI pixel ratio %.4f exceeds 10%%", pixelRatio)
	}
	fullBytes := full["bytes"].(int)
	optimizedBytes := optimized["bytes"].(int)
	if optimizedBytes*5 > fullBytes {
		t.Fatalf("ROI encoded bytes %d are not at least 80%% lower than full PNG %d", optimizedBytes, fullBytes)
	}
	if optimized["mime"] != "image/jpeg" || optimized["image_width"] != 240 || optimized["image_height"] != 240 {
		t.Fatalf("unexpected optimized metadata: %v", optimized)
	}
	health, ok := optimized["pixel_health"].(map[string]any)
	if !ok || health["mask"] != "none" || health["masked_fraction"] != float64(0) || health["child_surface_fraction"] != float64(0) {
		t.Fatalf("ROI/JPEG lost or changed pixel-health metadata: %v", optimized["pixel_health"])
	}
	space := optimized["coordinate_space"].(map[string]any)
	if space["origin_x"] != roiX || space["origin_y"] != roiY ||
		space["screen_width"] != roiWidth || space["screen_height"] != roiHeight ||
		space["image_width"] != 240 || space["image_height"] != 240 {
		t.Fatalf("ROI coordinate mapping changed: %v", space)
	}
	t.Logf("pixel_ratio=%.4f full_png_bytes=%d roi_jpeg_bytes=%d byte_reduction=%.2f%%",
		pixelRatio, fullBytes, optimizedBytes, 100*(1-float64(optimizedBytes)/float64(fullBytes)))
}
