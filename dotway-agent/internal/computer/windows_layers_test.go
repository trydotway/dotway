package computer

import (
	"image"
	"image/color"
	"testing"
)

// Build 772: the hollow Golden Control region has a full-monitor bounding
// box. Treating that box as a foreign layer skipped even a bright canvas.
func TestWindowsGoldenOcclusion(t *testing.T) {
	monitor := image.Rect(0, 0, 2560, 1600)
	for _, canvas := range []image.Rectangle{image.Rect(-11, -11, 2571, 1565), image.Rect(30, 60, 1110, 780), monitor} {
		for _, region := range []image.Rectangle{canvas.Intersect(monitor), image.Rect(100, 100, 310, 210)} {
			layout, _ := goldenLayoutFor(monitor, 144)
			stack := []windowsScopeLayer{}
			for i, r := range []image.Rectangle{layout.chip, layout.chip.Add(image.Pt(180, 160)), monitor} {
				hwnd := uintptr(i + 1)
				stack = append(stack, windowsScopeLayer{hwnd: hwnd, window: Window{Bounds: BoundsOf(r), PID: 1, WindowID: "agent"}, indicator: &goldenRegistration{hwnd: hwnd, pid: 1, windowID: "agent"}})
			}
			foreign := image.Rect(122, 122, 171, 185)
			stack = append(stack, windowsScopeLayer{hwnd: 4, window: Window{Bounds: BoundsOf(foreign)}}, windowsScopeLayer{hwnd: 5, window: Window{Bounds: BoundsOf(canvas), Controllable: true}})
			visible := visibleWindowsLayers(stack, region)
			if len(visible) != 2 || visible[0].hwnd != 4 || visible[1].hwnd != 5 {
				t.Fatalf("unexpected layers for %v: %+v", region, visible)
			}
			green := color.RGBA{33, 225, 65, 255}
			result := compositeScoped(region, []scopeLayer{{rect: foreign}, {rect: canvas, pixels: solid(canvas, green)}}).(*image.RGBA)
			if result.RGBAAt(0, 0) != green || result.RGBAAt(135-region.Min.X, 135-region.Min.Y) != (color.RGBA{0, 0, 0, 255}) {
				t.Fatal("lost canvas or foreign mask")
			}
			// A different HWND registration, even with identical geometry, invalidates the shot.
			changed := append([]windowsScopeLayer(nil), stack...)
			clone := *changed[2].indicator
			changed[2].indicator = &clone
			if sameWindowsStack(stack, changed) {
				t.Fatal("accepted registration replacement")
			}
			// Simulate the old bug and a full-monitor untrusted lookalike. Its
			// missing registration must still mask every underlying application.
			changed[2].indicator = nil
			if old := visibleWindowsLayers(changed, region); len(old) != 1 || old[0].hwnd != 3 {
				t.Fatal("unregistered covering window was ignored")
			}
		}
	}
}

func TestWindowsGoldenRegistration(t *testing.T) {
	reg := goldenRegistration{hwnd: 33, pid: 7, windowID: "bound"}
	w := Window{PID: 7, WindowID: "bound"}
	if !reg.matches(33, w, goldenClass) || reg.matches(34, w, goldenClass) || reg.matches(33, w, "Other") {
		t.Fatal("handle or class check")
	}
	for _, other := range []Window{{PID: 8, WindowID: "bound"}, {PID: 7, WindowID: "reused"}, {PID: 7, WindowID: "bound", Controllable: true}} {
		if reg.matches(33, other, goldenClass) {
			t.Fatal("non-indicator matched")
		}
	}
}

func TestWindowsIndicatorOnOffsetDisplays(t *testing.T) {
	for _, monitor := range []image.Rectangle{image.Rect(0, 0, 2560, 1600), image.Rect(-1920, 515, 0, 1595)} {
		dialog := image.Rect(961, 706, 1620, 935).Add(monitor.Min)
		stack := []windowsScopeLayer{
			{hwnd: 1, window: Window{Bounds: BoundsOf(monitor)}, indicator: &goldenRegistration{hwnd: 1}},
			{hwnd: 2, window: Window{Bounds: BoundsOf(dialog), Controllable: true}},
			{hwnd: 3, window: Window{Bounds: BoundsOf(monitor)}},
		}
		for _, region := range []image.Rectangle{dialog, monitor} {
			layers := visibleWindowsLayers(stack, region)
			if len(layers) == 0 || layers[0].hwnd != 2 {
				t.Fatalf("dialog occluded in %v", region)
			}
			if region == monitor && (len(layers) != 2 || layers[1].hwnd != 3) {
				t.Fatal("lost protected background")
			}
		}
	}
}
