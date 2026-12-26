package computer

import (
	"context"
	"errors"
	"image"
	"time"
)

// Pointer borrowing follows OpenSky's app/pointer.js and app/native.js (MIT,
// see third_party/OpenSky-LICENSE). A click needs the one real pointer for a
// few hundredths of a second. Where the person's own hand shares it, the
// pointer goes back to where the hand would have left it.
const (
	BorrowRest      = 15 * time.Millisecond  // before a click: apps notice what is under the pointer
	BorrowWheelRest = 100 * time.Millisecond // Chromium counts a wheel event twice when the pointer just arrived
	BorrowHold      = 30 * time.Millisecond  // after the input, before the pointer leaves
)

// ErrUserTookControl reports that the person is using the mouse or keyboard.
var ErrUserTookControl = errors.New("USER_TOOK_CONTROL: the person is using the mouse or keyboard")

// PointerBorrower sends one click or one wheel event at an exact point.
// A refusal before any event wraps ErrInputNotSent.
type PointerBorrower interface {
	BorrowClick(ctx context.Context, p image.Point, button string, count int) error
	// BorrowScroll takes a distance where positive scrolls down and 120 is
	// one notch of a classic wheel.
	BorrowScroll(ctx context.Context, p image.Point, dy int) error
}

// HandState is what the person's hands are doing. Keys holds system key codes
// that are down now; it never says what was typed.
type HandState struct {
	Pointer  image.Point
	Pressing bool
	Keys     []int
	// Shared is true when input moves the pointer the person sees and it is
	// not given back, so a moved pointer means the person took over.
	Shared bool
}

// HandReader reads the physical pointer and key state without waiting.
type HandReader interface {
	Hand(context.Context) (HandState, error)
}
