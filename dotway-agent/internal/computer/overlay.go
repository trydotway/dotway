package computer

import (
	"image"
	"path/filepath"
	"strings"
)

const (
	overlayTile  = 16
	overlayParts = 64
	// Less than this is a shadow or the edge of a letter.
	overlayAlpha = 32
)

// clearOverlay picks the windows above the ordinary ones that are large enough
// to hide the picture although most of them may be clear, such as the one of the
// Dock. What asks for a password always counts as a closed surface.
func clearOverlay(item darwinCGWindow, visible, region image.Rectangle, path string) bool {
	if item.layer <= 0 || path == "" {
		return false
	}
	switch name := strings.ToLower(filepath.Base(path)); name {
	case "loginwindow", "securityagent", "authorizationhost", "coreauthui", "securityuiagent", "usernotificationcenter", "universalaccessauthwarn":
		return false
	default:
		if passwordManager(name) {
			return false
		}
	}
	return int64(visible.Dx())*int64(visible.Dy())*4 >= int64(region.Dx())*int64(region.Dy())
}

// coveredParts returns the places of an overlay that are not clear, in tiles and
// with as few rectangles as rows allow. Too many of them become one.
func coveredParts(overlay *image.RGBA) []image.Rectangle {
	bounds := overlay.Bounds()
	var parts, above []image.Rectangle
	for y := bounds.Min.Y; y < bounds.Max.Y; y += overlayTile {
		var row []image.Rectangle
		for x := bounds.Min.X; x < bounds.Max.X; x += overlayTile {
			tile := image.Rect(x, y, x+overlayTile, y+overlayTile).Intersect(bounds)
			if !tileCovered(overlay, tile) {
				continue
			}
			if last := len(row) - 1; last >= 0 && row[last].Max.X == tile.Min.X {
				row[last].Max.X = tile.Max.X
			} else {
				row = append(row, tile)
			}
		}
		// A run as wide as the one above it makes that one longer.
		var open []image.Rectangle
		for _, run := range row {
			for _, part := range above {
				if part.Min.X == run.Min.X && part.Max.X == run.Max.X {
					run.Min.Y = part.Min.Y
				}
			}
			open = append(open, run)
		}
		for _, part := range above {
			if !continues(part, open) {
				parts = append(parts, part)
			}
		}
		above = open
	}
	parts = append(parts, above...)
	if len(parts) <= overlayParts {
		return parts
	}
	var all image.Rectangle
	for _, part := range parts {
		all = all.Union(part)
	}
	return []image.Rectangle{all}
}

func continues(part image.Rectangle, open []image.Rectangle) bool {
	for _, run := range open {
		if run.Min == part.Min && run.Max.X == part.Max.X {
			return true
		}
	}
	return false
}

func tileCovered(overlay *image.RGBA, tile image.Rectangle) bool {
	for y := tile.Min.Y; y < tile.Max.Y; y++ {
		row := overlay.Pix[overlay.PixOffset(tile.Min.X, y) : overlay.PixOffset(tile.Max.X-1, y)+4]
		for i := 3; i < len(row); i += 4 {
			if row[i] >= overlayAlpha {
				return true
			}
		}
	}
	return false
}
