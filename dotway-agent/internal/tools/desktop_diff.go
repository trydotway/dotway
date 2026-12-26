package tools

import (
	"bytes"
	"image"

	"dotway.dev/agent/internal/computer"
)

// Local change detection for screenshots (Spec012 FR-012-013..015). It works on
// frames that are already resized and before any encoder runs. Nothing calls it
// yet: T012-021 wires it into screen_capture and desktop_use after gate G0.

const (
	diffTile = 16
	// A pixel differs when |dR|+|dG|+|dB| is above this. It hides rendering
	// noise; one changed pixel above it is enough to change a tile.
	diffPixelThreshold = 30
	// A change is minor while its bounding rectangle stays within a tenth of
	// the frame.
	diffMinorDivisor = 10
	// A shell surface at least this thick, compared with its display, is the
	// wallpaper host or a full-screen Dock window, not a taskbar.
	shellBarMaxDivisor = 5
)

type frameChange string

const (
	frameUnknown frameChange = "unknown" // the frames cannot be compared
	frameSame    frameChange = "none"
	frameMinor   frameChange = "minor"
	frameMajor   frameChange = "major"
)

type frameDiff struct {
	Change frameChange
	// Rect bounds the changed tiles in frame pixels. It is set for minor only:
	// the scan stops as soon as the result is major.
	Rect image.Rectangle
}

// diffFrames compares two frames of the same capture target and size. Pixels
// inside a mask rectangle are ignored; alpha always is.
func diffFrames(previous, current *image.RGBA, mask []image.Rectangle) frameDiff {
	if previous == nil || current == nil || previous.Rect.Empty() || previous.Rect.Size() != current.Rect.Size() {
		return frameDiff{Change: frameUnknown}
	}
	width, height := current.Rect.Dx(), current.Rect.Dy()
	frame := image.Rect(0, 0, width, height)
	limit := width * height / diffMinorDivisor
	var changed image.Rectangle
	for y := 0; y < height; y += diffTile {
		rows := min(diffTile, height-y)
		if equalRows(previous, current, y, rows, width) {
			continue
		}
		for x := 0; x < width; x += diffTile {
			tile := image.Rect(x, y, x+diffTile, y+diffTile).Intersect(frame)
			if tile.In(changed) || !tileDiffers(previous, current, tile, mask) {
				continue
			}
			changed = changed.Union(tile)
			if changed.Dx()*changed.Dy() > limit {
				return frameDiff{Change: frameMajor}
			}
		}
	}
	if changed.Empty() {
		return frameDiff{Change: frameSame}
	}
	return frameDiff{Change: frameMinor, Rect: changed}
}

func equalRows(a, b *image.RGBA, y, rows, width int) bool {
	for i := y; i < y+rows; i++ {
		if !bytes.Equal(a.Pix[i*a.Stride:][:width*4], b.Pix[i*b.Stride:][:width*4]) {
			return false
		}
	}
	return true
}

func tileDiffers(a, b *image.RGBA, tile image.Rectangle, mask []image.Rectangle) bool {
	masked := false
	for _, m := range mask {
		if tile.In(m) {
			return false
		}
		masked = masked || tile.Overlaps(m)
	}
	for y := tile.Min.Y; y < tile.Max.Y; y++ {
		rowA := a.Pix[y*a.Stride+tile.Min.X*4:][:tile.Dx()*4]
		rowB := b.Pix[y*b.Stride+tile.Min.X*4:][:tile.Dx()*4]
		if bytes.Equal(rowA, rowB) {
			continue
		}
		for i := 0; i < len(rowA); i += 4 {
			delta := desktopAbsInt(int(rowA[i])-int(rowB[i])) +
				desktopAbsInt(int(rowA[i+1])-int(rowB[i+1])) +
				desktopAbsInt(int(rowA[i+2])-int(rowB[i+2]))
			if delta > diffPixelThreshold && !(masked && inAny(image.Pt(tile.Min.X+i/4, y), mask)) {
				return true
			}
		}
	}
	return false
}

func inAny(p image.Point, rects []image.Rectangle) bool {
	for _, r := range rects {
		if p.In(r) {
			return true
		}
	}
	return false
}

// shellBarMask returns the taskbars and docks that are visible in a
// full-display capture, in pixels of the resized frame. Window and region
// captures must not use it.
//
// windows is the window stack from front to back. Only surfaces the platform
// verified as shell chrome count, and only the part that no other window
// covers: a full-screen application in front of the taskbar stays compared.
// Every doubt leaves pixels in the comparison, which costs an image, never a
// missed change.
func shellBarMask(displays []computer.Display, windows []computer.Window, capture image.Rectangle, width, height int) []image.Rectangle {
	if capture.Empty() || width <= 0 || height <= 0 {
		return nil
	}
	var mask, front []image.Rectangle
	for _, w := range windows {
		rect := boundsRect(w.Bounds)
		if !w.ShellSurface {
			front = append(front, rect)
			continue
		}
		for _, d := range displays {
			display := boundsRect(d.Bounds)
			bar := rect.Intersect(display)
			if bar.Empty() || bar.Dx()*shellBarMaxDivisor >= display.Dx() && bar.Dy()*shellBarMaxDivisor >= display.Dy() {
				continue
			}
			for _, part := range subtractRects(bar.Intersect(capture), front) {
				if scaled := scaleInward(part, capture, width, height); !scaled.Empty() {
					mask = append(mask, scaled)
				}
			}
		}
	}
	return mask
}

func boundsRect(b computer.Bounds) image.Rectangle {
	return image.Rect(b.X, b.Y, b.X+b.Width, b.Y+b.Height)
}

func subtractRects(rect image.Rectangle, cuts []image.Rectangle) []image.Rectangle {
	parts := []image.Rectangle{rect}
	for _, cut := range cuts {
		var next []image.Rectangle
		for _, r := range parts {
			c := r.Intersect(cut)
			if c.Empty() {
				next = append(next, r)
				continue
			}
			for _, piece := range []image.Rectangle{
				{Min: r.Min, Max: image.Pt(r.Max.X, c.Min.Y)},
				{Min: image.Pt(r.Min.X, c.Max.Y), Max: r.Max},
				{Min: image.Pt(r.Min.X, c.Min.Y), Max: image.Pt(c.Min.X, c.Max.Y)},
				{Min: image.Pt(c.Max.X, c.Min.Y), Max: image.Pt(r.Max.X, c.Max.Y)},
			} {
				if !piece.Empty() {
					next = append(next, piece)
				}
			}
		}
		parts = next
	}
	return parts
}

// scaleInward maps a screen rectangle to frame pixels and keeps only pixels
// that lie completely inside it. An edge pixel also averages application
// content, so it is never masked.
func scaleInward(rect, capture image.Rectangle, width, height int) image.Rectangle {
	rect = rect.Sub(capture.Min)
	up := func(v, to, from int) int { return (v*to + from - 1) / from }
	scaled := image.Rectangle{
		Min: image.Pt(up(rect.Min.X, width, capture.Dx()), up(rect.Min.Y, height, capture.Dy())),
		Max: image.Pt(rect.Max.X*width/capture.Dx(), rect.Max.Y*height/capture.Dy()),
	}
	if scaled.Empty() {
		return image.Rectangle{}
	}
	return scaled
}
