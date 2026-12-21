package tools

import (
	"bytes"
	"image"
	"math"

	"dotway.dev/agent/internal/computer"
)

// pixelHealth tells a caller why a scoped frame is black. Without it a policy
// mask, a window that really is one color and an ordinary frame all look like
// the same healthy image. A failed render never gets here: CAPTURE_INVALID.
type pixelHealth struct {
	report  computer.CaptureReport
	uniform bool
}

func newPixelHealth(report computer.CaptureReport, img image.Image) *pixelHealth {
	if report.Area <= 0 {
		return nil // the backend did not measure this frame
	}
	return &pixelHealth{report: report, uniform: uniformImage(img)}
}

func uniformImage(img image.Image) bool {
	m, ok := img.(*image.RGBA)
	if !ok || m.Bounds().Empty() {
		return false
	}
	width := m.Bounds().Dx() * 4
	first := m.Pix[:width]
	for x := 4; x < width; x += 4 {
		if !bytes.Equal(first[x:x+4], first[:4]) {
			return false
		}
	}
	for y := 1; y < m.Bounds().Dy(); y++ {
		if !bytes.Equal(m.Pix[y*m.Stride:y*m.Stride+width], first) {
			return false
		}
	}
	return true
}

func (h *pixelHealth) reason() (code, detail string) {
	masked := h.report.Outside + h.report.ChildSurface
	switch {
	case h.report.ChildSurface*2 >= h.report.Area:
		return "CHILD_SURFACE_MASKED", "Most of this frame is black by policy, not a failed capture: a separate process draws the content of the in-scope window and that surface is not approved. Another capture gives the same result. Tell the device owner; do not guess the content."
	case masked == h.report.Area:
		return "OUT_OF_SCOPE_MASKED", "The whole frame is black by policy: no in-scope window is visible in this region. Observe the intended window instead."
	case h.uniform:
		return "UNIFORM_CONTENT", "The capture succeeded and the visible window content is one single color."
	}
	return "", ""
}

func (h *pixelHealth) toMap() map[string]any {
	// Round down so a partly visible frame is never reported as fully masked.
	fraction := func(n int) float64 { return math.Floor(float64(n)/float64(h.report.Area)*1000) / 1000 }
	masked := h.report.Outside + h.report.ChildSurface
	mask := "partial"
	switch masked {
	case 0:
		mask = "none"
	case h.report.Area:
		mask = "full"
	}
	out := map[string]any{"mask": mask, "masked_fraction": fraction(masked), "child_surface_fraction": fraction(h.report.ChildSurface)}
	if code, detail := h.reason(); code != "" {
		out["reason"], out["detail"] = code, detail
	}
	return out
}
