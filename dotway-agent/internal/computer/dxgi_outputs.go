package computer

import "image"

// dxgiMaxWatchedOutputs bounds how many duplicated outputs one settle watch
// may hold open for a window that spans monitors.
const dxgiMaxWatchedOutputs = 4

// dxgiSelectOutputs picks the desktop outputs a window overlaps for DXGI
// dirty-rect watching. The window must lie entirely on the picked outputs.
// Cloned outputs (identical rectangles) are counted once; partially
// overlapping outputs are ambiguous and refused, as is a window that needs
// more than limit outputs. A refusal falls back to hash settle.
func dxgiSelectOutputs(window image.Rectangle, outputs []image.Rectangle, limit int) ([]int, bool) {
	if window.Empty() || limit <= 0 {
		return nil, false
	}
	var picked []int
	var area int64
	for i, output := range outputs {
		part := output.Intersect(window)
		if part.Empty() {
			continue
		}
		duplicate := false
		for _, j := range picked {
			if outputs[j] == output {
				duplicate = true
				break
			}
			if outputs[j].Overlaps(output) {
				return nil, false
			}
		}
		if duplicate {
			continue
		}
		if len(picked) == limit {
			return nil, false
		}
		picked = append(picked, i)
		area += int64(part.Dx()) * int64(part.Dy())
	}
	return picked, len(picked) > 0 && area == int64(window.Dx())*int64(window.Dy())
}
