package computer

import "image"

const goldenClass = "DotwayGoldenControlV1"

// Only a live entry in this Agent's private HWND registry supplies this
// identity. WindowID binds the HWND, PID and creator thread.
type goldenRegistration struct {
	hwnd     uintptr
	pid      int
	windowID string
}

func (r goldenRegistration) matches(hwnd uintptr, w Window, class string) bool {
	return hwnd != 0 && r.hwnd == hwnd && r.pid > 0 && r.pid == w.PID && r.windowID != "" && r.windowID == w.WindowID && !w.Controllable && class == goldenClass
}

type windowsScopeLayer struct {
	hwnd      uintptr
	window    Window
	indicator *goldenRegistration
}

func sameWindowsStack(a, b []windowsScopeLayer) bool {
	if len(a) != len(b) {
		return false
	}
	for i, layer := range a {
		if layer != b[i] {
			return false
		}
	}
	return true
}

// Keep every HWND (including registration identity) for the pre/post
// stability check. Only the private per-window compositor omits the local
// indicator. Its hollow frame's bounding box would mask the entire monitor.
// No desktop pixels are sampled and every other layer still needs a grant.
func visibleWindowsLayers(stack []windowsScopeLayer, region image.Rectangle) []windowsScopeLayer {
	visible := make([]windowsScopeLayer, 0, len(stack))
	var covers []image.Rectangle
	for _, item := range stack {
		if item.indicator != nil {
			continue
		}
		w := item.window
		rect := image.Rect(w.X, w.Y, w.X+w.Width, w.Y+w.Height)
		if scopeLayerHidden(rect, region, covers) {
			continue
		}
		covers = append(covers, rect.Intersect(region))
		visible = append(visible, item)
	}
	return visible
}

// maskForeignWindows paints the given desktop rectangles opaque black.
func maskForeignWindows(out *image.RGBA, rect image.Rectangle, groups ...[]image.Rectangle) {
	if out == nil {
		return
	}
	for _, bounds := range groups {
		for _, child := range bounds {
			visible := child.Intersect(rect).Sub(rect.Min).Add(out.Bounds().Min).Intersect(out.Bounds())
			for y := visible.Min.Y; y < visible.Max.Y; y++ {
				start := out.PixOffset(visible.Min.X, y)
				row := out.Pix[start : start+visible.Dx()*4]
				clear(row)
				for i := 3; i < len(row); i += 4 {
					row[i] = 255
				}
			}
		}
	}
}
