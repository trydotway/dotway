package computer

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type portalInputKey struct{}

// WithPortalInput marks the one call that may send mouse and keyboard input
// through the RemoteDesktop portal, and ask for that. It allows no picture.
func WithPortalInput(ctx context.Context) context.Context {
	return context.WithValue(ctx, portalInputKey{}, true)
}

// PortalInput reports the mark of WithPortalInput.
func PortalInput(ctx context.Context) bool {
	marked, _ := ctx.Value(portalInputKey{}).(bool)
	return marked
}

// InputDevices are the kinds of input that the person can allow, as the
// RemoteDesktop portal counts them. They are asked for and kept one by one.
type InputDevices uint32

const (
	InputKeyboard InputDevices = 1
	InputPointer  InputDevices = 2
	inputDevices               = InputKeyboard | InputPointer
)

// Has reports whether every kind of want is allowed.
func (d InputDevices) Has(want InputDevices) bool { return d&want == want }

// Names are the words of tool answers.
func (d InputDevices) Names() []string {
	names := []string{}
	if d.Has(InputPointer) {
		names = append(names, "mouse")
	}
	if d.Has(InputKeyboard) {
		names = append(names, "keyboard")
	}
	return names
}

// InputGrant is what the desktop reported after the person answered its dialog.
type InputGrant struct {
	Devices InputDevices
	// Clipboard: the person let Dotway use the clipboard for text that the
	// keyboard layout does not have.
	Clipboard bool
	// Pictures: the same dialog shared the display too, for pictures of it. Without
	// devices the person left Allow Remote Interaction off.
	Pictures bool
	Since    time.Time
}

// ErrInputShareAgain means that no remembered consent for input can be used.
var ErrInputShareAgain = errors.New("INPUT_PERMISSION_REQUIRED: the person at this device has to allow mouse and keyboard again")

// ErrInteractionOff: the person shared the display in that dialog, but did not
// turn input on.
var ErrInteractionOff = fmt.Errorf("%w: the person shared without Allow Remote Interaction", ErrConsentRequired)

// ErrNoDisplayChosen: the person pressed Share without a display.
var ErrNoDisplayChosen = fmt.Errorf("%w: the person chose no display", ErrConsentRequired)

// ErrTextNotTaken: the shortcut was sent, but no program asked for the text.
var ErrTextNotTaken = errors.New("TEXT_NOT_TAKEN: the shortcut for pasting was sent, but no program took the text; the keyboard may be somewhere else, or the program pastes in another way")

// ErrOutsideShare: the wanted part is not on the display that the person chose.
var ErrOutsideShare = errors.New("OUTSIDE_SHARED_DISPLAY: this part is not on the display that the person shared")

// HeldInputShare is a consent for input that the person has just given.
type HeldInputShare interface {
	HeldScreenShare
	Grant() InputGrant
}

// InputShares is implemented by a backend whose operating system lets the
// person allow mouse and keyboard in a dialog of its own. That dialog shares the
// display too, so one answer there can be enough for pictures and input. A consent
// of ScreenShares never stands for input.
type InputShares interface {
	// InputShareRoute reports whether this call goes through that dialog.
	InputShareRoute(context.Context) bool
	RememberedInputShare(ScreenShareOwner) (InputGrant, bool)
	// AskInputShare opens the dialog for exactly these devices and the pictures of
	// one display, and waits. Without devices in the answer the person shared the
	// display only.
	AskInputShare(context.Context, ScreenShareOwner, InputDevices) (HeldInputShare, error)
	ForgetInputShare(context.Context, ScreenShareOwner) error
	// PicturesOnly makes such an answer without devices the consent for pictures.
	PicturesOnly(ctx context.Context, input, screen ScreenShareOwner) error
	// OpenInput starts a session for one piece of work: with the consent just
	// given, or with the remembered one and then without a dialog.
	OpenInput(context.Context, ScreenShareOwner, HeldInputShare) (InputSession, error)
	// DesktopWindows lists what programs tell the accessibility service about
	// their windows. Many programs tell nothing.
	DesktopWindows(context.Context) (ToldWindows, error)
	// PersonIdle is the time since the last input of anybody, also of a
	// session of OpenInput.
	PersonIdle(context.Context) (time.Duration, error)
}

// InputSession sends input to one display that the person chose. Every method
// returns an error joined with ErrInputNotSent if nothing has left Dotway.
type InputSession interface {
	Grant() InputGrant
	// Display is the chosen one. Positions below are pixels of the desktop.
	Display() Display
	Move(ctx context.Context, x, y int) error
	Button(ctx context.Context, button string, down bool) error
	Scroll(ctx context.Context, dx, dy int) error
	Key(context.Context, KeyChord) error
	// WithModifiers holds the modifiers down while do runs.
	WithModifiers(ctx context.Context, mods Modifier, do func(context.Context) error) error
	// Type returns how the text went: "keys", or "clipboard".
	Type(ctx context.Context, text string, paste KeyChord) (TypedText, error)
	// Sent is the time of the last event, zero before the first.
	Sent() time.Time
	// Ended is closed when the desktop or the person ended the session.
	Ended() <-chan struct{}
	// Close lets go of everything that is still held down.
	Close() error
}

// TypedText tells how a text was sent.
type TypedText struct {
	Way string // "keys" or "clipboard"
	// ClipboardLost: something other than text was in the clipboard before and
	// could not be put back.
	ClipboardLost bool
}

// ToldWindow is a window that its program describes itself.
type ToldWindow struct {
	App, Title, Process string
	PID                 int
	Active              bool
	// Guarded is why no input may be sent while this window is open: a dialog
	// that gives permissions, a window of Dotway, a password prompt.
	Guarded string
}

type ToldWindows []ToldWindow

// Active is the window that says it has the keyboard, if any does.
func (l ToldWindows) Active() (ToldWindow, bool) {
	for _, w := range l {
		if w.Active {
			return w, true
		}
	}
	return ToldWindow{}, false
}

// Guarded is the first window that keeps input away.
func (l ToldWindows) Guarded() (ToldWindow, bool) {
	for _, w := range l {
		if w.Guarded != "" {
			return w, true
		}
	}
	return ToldWindow{}, false
}

// ClickThrough is implemented by a badge that lies above the programs and can
// let a click of Dotway pass to the one below it. Without it the click would
// press Stop.
type ClickThrough interface {
	LetThrough(ctx context.Context, on bool) error
}

// LetThrough asks the badge of this call for that.
func LetThrough(ctx context.Context, on bool) error {
	badge, ok := requestedCurtain(ctx).(ClickThrough)
	if !ok {
		return ErrUnavailable
	}
	return badge.LetThrough(ctx, on)
}
