package computer

import (
	"errors"
	"image"
	"time"
)

// macOS places windows in points and draws two pixels for each. The card is
// laid out once, in pixels, so that a line can never break differently in the
// picture and in the window around it.
const (
	badgePixelsPerPoint = 2
	badgePointDPI       = 96 * badgePixelsPerPoint
)

// badgeLayoutInPoints returns the window in points and the same layout in the
// pixels of the shared renderer. prompt is nil for the compact badge.
func badgeLayoutInPoints(monitor image.Rectangle, prompt *BadgePrompt, b *badgePainter) (points, pixels goldenLayout, ok bool) {
	large := image.Rectangle{Min: monitor.Min.Mul(badgePixelsPerPoint), Max: monitor.Max.Mul(badgePixelsPerPoint)}
	if prompt == nil {
		pixels, ok = goldenLayoutFor(large, badgePointDPI)
	} else {
		pixels, ok = goldenPromptLayout(large, badgePointDPI, *prompt, b)
		ok = ok && b.promptFits(*prompt, pixels)
	}
	if !ok {
		return goldenLayout{}, goldenLayout{}, false
	}
	half := func(r image.Rectangle) image.Rectangle {
		at := image.Pt(floorDiv(r.Min.X, badgePixelsPerPoint), floorDiv(r.Min.Y, badgePixelsPerPoint))
		return image.Rectangle{Min: at, Max: at.Add(r.Size().Div(badgePixelsPerPoint))}
	}
	points = goldenLayout{monitor: monitor, chip: half(pixels.chip), stop: half(pixels.stop)}
	return points, pixels, points.chip.In(monitor)
}

// ErrQuestionTooLong names what an agent can change. Without it the renderer
// ends without a word.
var ErrQuestionTooLong = errors.New("the question or an option is too long for the badge; use at most three short lines")

// questionFitsBadge does not depend on the size of the display.
func questionFitsBadge(p BadgePrompt) bool {
	brush, err := newBadge(badgePointDPI)
	if err != nil {
		return false
	}
	_, _, ok := badgeLayoutInPoints(image.Rect(0, 0, 1280, 800), &p, brush)
	return ok
}

func floorDiv(n, d int) int {
	if n < 0 {
		return -((-n + d - 1) / d)
	}
	return n / d
}

// promptAge is the age that the shared renderer draws. An answered card closes
// the way it opened.
func promptAge(started, retract, now time.Time) time.Duration {
	if !retract.IsZero() {
		return max(0, promptExpandTime-now.Sub(retract))
	}
	return now.Sub(started)
}
