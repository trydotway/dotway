package tools

import "image"

// changePlan decides what an observation with if_changed_from sends (Spec012
// contracts/observation.md). T012-021 connects it to screen_capture and
// desktop_use after gate G0.
type changePlan struct {
	Change frameChange
	// Hash identifies the frame the caller now knows.
	Hash string
	// Image is nil for none, a crop for minor and the normal frame otherwise.
	Image *image.RGBA
	// Area is the part of the source that Image shows.
	Area image.Rectangle
	// Changed bounds the changed pixels in the source. It is set for minor.
	Changed image.Rectangle
}

// planChange compares frame, the resized form of source, with the reference
// that the caller named. Nothing is encoded here, so none costs no encoder run.
func (r *referenceFrames) planChange(key referenceKey, since, hash string, source, frame *image.RGBA, mask []image.Rectangle) changePlan {
	diff := r.diff(key, since, frame, mask)
	switch diff.Change {
	case frameSame:
		return changePlan{Change: frameSame, Hash: since}
	case frameMinor:
		padded := diff.Rect.Inset(-diffTile).Intersect(frame.Rect)
		area := scaleOutward(padded, frame.Rect.Size(), source.Rect.Size())
		return changePlan{
			Change: frameMinor, Hash: hash, Area: area, Image: cropForModel(source, area, frame.Rect.Size()),
			Changed: scaleOutward(diff.Rect, frame.Rect.Size(), source.Rect.Size()),
		}
	default:
		return changePlan{Change: diff.Change, Hash: hash, Image: frame, Area: source.Rect}
	}
}

// scaleOutward maps a rectangle of the resized frame to source pixels and
// keeps every source pixel that contributed to it.
func scaleOutward(rect image.Rectangle, from, to image.Point) image.Rectangle {
	up := func(v, to, from int) int { return (v*to + from - 1) / from }
	return image.Rect(rect.Min.X*to.X/from.X, rect.Min.Y*to.Y/from.Y,
		up(rect.Max.X, to.X, from.X), up(rect.Max.Y, to.Y, from.Y))
}

// cropForModel copies an area at source resolution. Vision cost follows the
// number of pixels, so a crop of a large screen is reduced until it has at most
// half the pixels of the normal frame, and at most the normal longest edge.
func cropForModel(source *image.RGBA, area image.Rectangle, frame image.Point) *image.RGBA {
	crop := image.NewRGBA(image.Rectangle{Max: area.Size()})
	for y := range area.Dy() {
		from := (area.Min.Y+y)*source.Stride + area.Min.X*4
		copy(crop.Pix[y*crop.Stride:][:area.Dx()*4], source.Pix[from:])
	}
	width, height := targetSize(area.Dx(), area.Dy(), max(frame.X, frame.Y))
	for width*height*2 > frame.X*frame.Y && max(width, height) > 1 {
		width, height = targetSize(area.Dx(), area.Dy(), max(width, height)*9/10)
	}
	if width == area.Dx() && height == area.Dy() {
		return crop
	}
	small := resizeArea(crop, width, height)
	if small != crop {
		releaseRGBA(crop)
	}
	return small
}
