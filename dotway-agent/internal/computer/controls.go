package computer

import (
	"context"
	"errors"
	"image"
	"time"
)

// Control is what the accessibility service knows about one control. It never
// carries what a field contains.
type Control struct {
	ID     string // stays the same while the control exists
	Role   string // like SemanticElement.Role
	Name   string // the label; ControlFinder gives up to ControlMaxNameBytes
	Bounds image.Rectangle
	PID    int
	Hidden bool // only from ControlFinder: not in the visible part of its window
}

// ControlMaxNameBytes is what ControlFinder reads of one label. A link around a
// whole article, or a paragraph, has far more than SemanticMaxLabelBytes.
const ControlMaxNameBytes = 4096

// ControlLimit bounds one question to the accessibility service.
const ControlLimit = 400 * time.Millisecond

const (
	controlFindLimit = 2 * time.Second // a long page has thousands of controls
	controlFindMost  = 1000
)

// ControlProber answers two questions of a person who uses the screen: what
// would this click press, and where would these keys go. It only reads.
type ControlProber interface {
	// ControlAt prefers the button, link or menu item around the point over
	// the text or picture inside it.
	ControlAt(context.Context, image.Point) (Control, error)
	FocusedControl(context.Context) (Control, error)
}

// ControlFinder finds controls by the words on them. It only reads.
type ControlFinder interface {
	// ControlsNamed lists the controls of w, the window in front, whose label
	// contains text in upper or lower case. Those scrolled out of sight are
	// marked Hidden. An empty text lists all controls in sight.
	ControlsNamed(ctx context.Context, w Window, text string) ([]Control, error)
}

// ErrNoPress means that nothing was sent.
var ErrNoPress = errors.New("this control has no action of its own, so nothing was sent; use click")

// ControlPresser does what a press on a control does, through the accessibility
// service: the pointer does not move. It finds c again in w, the window in
// front, and checks the input context right before the action. how names the
// action. An error without ErrInputNotSent, ErrNoPress or ErrSemanticStale
// leaves the outcome open.
type ControlPresser interface {
	PressControl(ctx context.Context, w Window, c Control) (how string, err error)
}

// DisplayKeeper keeps the displays lit while somebody works on them from
// afar. Programs stop painting on a sleeping display, so without it every
// picture shows what was there before, or nothing.
type DisplayKeeper interface {
	// KeepDisplayOn restarts the time after which the display would sleep. If
	// it is off already, it is woken, and woken is true once it is lit.
	KeepDisplayOn(context.Context) (woken bool, err error)
}
