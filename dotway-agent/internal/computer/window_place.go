package computer

import "image"

// placedRect is where a window goes: at a given corner, or at the same relative
// place of the free part of the new display. It never exceeds that part, so the
// title bar stays within reach.
func placedRect(window, from, to image.Rectangle, at, size *image.Point) image.Rectangle {
	w, h := window.Dx(), window.Dy()
	if size != nil {
		w, h = size.X, size.Y
	}
	w, h = min(w, to.Dx()), min(h, to.Dy())
	corner := to.Min
	switch {
	case at != nil:
		corner = *at
	default:
		corner.X += relative(window.Min.X-from.Min.X, from.Dx()-window.Dx(), to.Dx()-w)
		corner.Y += relative(window.Min.Y-from.Min.Y, from.Dy()-window.Dy(), to.Dy()-h)
	}
	corner.X = max(to.Min.X, min(corner.X, to.Max.X-w))
	corner.Y = max(to.Min.Y, min(corner.Y, to.Max.Y-h))
	return image.Rectangle{Min: corner, Max: corner.Add(image.Pt(w, h))}
}

// relative keeps a distance in proportion to the free space.
func relative(distance, free, newFree int) int {
	if free <= 0 || newFree <= 0 {
		return 0
	}
	return max(0, min(distance, free)) * newFree / free
}

// mostlyOn tells whether most of the window lies on the display.
func mostlyOn(window, display image.Rectangle) bool {
	on := window.Intersect(display)
	return int64(on.Dx())*int64(on.Dy())*2 > int64(window.Dx())*int64(window.Dy())
}
