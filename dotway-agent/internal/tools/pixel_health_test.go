package tools

import (
	"context"
	"image"
	"image/color"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

type reportedCapture struct {
	*scopedFixture
	report computer.CaptureReport
	fill   color.RGBA
	marked bool // one pixel differs
}

func (f *reportedCapture) CaptureScoped(ctx context.Context, rect image.Rectangle, _ func(computer.Window) bool) (image.Image, error) {
	img := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = f.fill.R, f.fill.G, f.fill.B, 255
	}
	if f.marked {
		img.Pix[len(img.Pix)-4]++
	}
	computer.ReportCapture(ctx, f.report)
	return img, nil
}

func TestPixelHealthSeparatesMaskUniformAndOrdinaryFrames(t *testing.T) {
	black := color.RGBA{A: 255}
	for _, tc := range []struct {
		name, reason, mask string
		report             computer.CaptureReport
		marked             bool
		fraction, child    float64
	}{
		// The measured EgoLite frame: 2571x1565 with a 2560x1554 masked renderer.
		{"egolite", "CHILD_SURFACE_MASKED", "partial", computer.CaptureReport{Area: 2571 * 1565, Outside: 2560 * 11, ChildSurface: 2560 * 1554}, true, 0.995, 0.988},
		{"all child", "CHILD_SURFACE_MASKED", "full", computer.CaptureReport{Area: 100, ChildSurface: 100}, false, 1, 1},
		{"out of scope", "OUT_OF_SCOPE_MASKED", "full", computer.CaptureReport{Area: 100, Outside: 100}, false, 1, 0},
		{"black content", "UNIFORM_CONTENT", "none", computer.CaptureReport{Area: 100}, false, 0, 0},
		{"ordinary", "", "none", computer.CaptureReport{Area: 100}, true, 0, 0},
		{"small masked popup", "", "partial", computer.CaptureReport{Area: 100000, Outside: 30}, true, 0, 0},
		{"not measured", "", "", computer.CaptureReport{}, false, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, f, g := newScopedFixture()
			g.granted[f.window.ScopeID] = true
			v.backend = &reportedCapture{scopedFixture: f, report: tc.report, fill: black, marked: tc.marked}
			response, state, _ := runV2(t, v, v2Args(map[string]any{"type": "observe", "mode": "window", "max_edge": 300}))
			if state["status"] != "ready" || response["isError"] == true {
				t.Fatalf("a policy mask or real black content is not a failed call: %+v", state)
			}
			v2Health, _ := state["observation"].(map[string]any)["pixel_health"].(map[string]any)

			ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "qa", DeviceID: "qa", ComputerUse: true})
			raw, err := v.screenCaptureRegion(ctx, map[string]any{
				"x": 0, "y": 0, "width": f.window.Width, "height": f.window.Height, "format": "png",
			})
			if err != nil {
				t.Fatal(err)
			}
			v1Health, _ := raw.(map[string]any)["structuredContent"].(map[string]any)["pixel_health"].(map[string]any)

			summary := state["summary"].(string)
			if _, named, _ := strings.Cut(summary, "; frame: "); named != tc.reason {
				t.Fatalf("summary %q", summary)
			}
			for tool, health := range map[string]map[string]any{"desktop.use": v2Health, "screen.capture": v1Health} {
				if tc.mask == "" {
					if health != nil {
						t.Fatalf("%s reported an unmeasured frame: %+v", tool, health)
					}
					continue
				}
				reason, _ := health["reason"].(string)
				if reason != tc.reason || health["mask"] != tc.mask || health["masked_fraction"] != tc.fraction || health["child_surface_fraction"] != tc.child {
					t.Fatalf("%s: %+v", tool, health)
				}
			}
		})
	}
}
