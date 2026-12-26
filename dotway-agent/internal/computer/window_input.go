package computer

import (
	"context"
	"errors"
	"image"
)

// A person and an AI can work at the same time when the AI stays in one window
// that is not in front (Spec 014, FR-014-031). WithWorkWindow names that window
// for one call. Every look and every action of the call then concerns it alone:
//
//   - pictures come from the window itself, also where another one covers it,
//   - controls are pressed through UI Automation,
//   - pointer input is sent to the window as messages, with the rights Windows
//     gives one program over another,
//   - the pointer, the keyboard and the window in front stay with the person.
//
// The checks of permission are the same as for the window in front.
type workWindowKey struct{}

func WithWorkWindow(ctx context.Context, windowID string) context.Context {
	return context.WithValue(ctx, workWindowKey{}, windowID)
}

// WorkWindow is the window of this call, or "" for the one in front.
func WorkWindow(ctx context.Context) string {
	id, _ := ctx.Value(workWindowKey{}).(string)
	return id
}

// WindowFinder finds one open window without touching it. Several matches are
// ErrAppAmbiguous.
type WindowFinder interface {
	FindWindow(ctx context.Context, target AppTarget, title string) (Window, error)
}

// ErrWorkWindow means that a window cannot be worked in from behind. Nothing
// was sent.
var ErrWorkWindow = errors.New("this cannot be done in a window that is not in front")

// ErrBehind comes from a look at one place of the work window while another
// program stands over it. Windows then only tells about that program.
var ErrBehind = errors.New("another program stands over this place of the window")

// WindowPlacer moves a window, on one display or to another one.
type WindowPlacer interface {
	// PlaceWindow puts w on the display. at is the new corner in screen pixels;
	// without it the window keeps its relative place. size is optional too. The
	// window keeps its state (maximized) and its place among the others, and is
	// never larger than the part of the display that programs may use.
	PlaceWindow(ctx context.Context, w Window, display Display, at, size *image.Point) (Window, error)
	// DragWindow drags w by its title bar along points. Nothing is pressed when
	// the first point is not a title bar, and the pointer leaves the window only
	// after Windows says that it is moving exactly this window.
	DragWindow(ctx context.Context, w Window, points []image.Point) error
}

// ErrNotTitleBar comes before any input.
var ErrNotTitleBar = errors.New("a drag that ends outside the window has to begin on its title bar")
