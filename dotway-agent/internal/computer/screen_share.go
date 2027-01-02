package computer

import (
	"context"
	"errors"
	"time"
)

// ErrScreenShareAgain means that no remembered consent of the person can be
// used for this picture. The person has to be asked again.
var ErrScreenShareAgain = errors.New("SCREEN_PERMISSION_REQUIRED: the person at this device has to allow the screen again")

// ScreenShareOwner says whose consent it is. A remembered consent is used only
// for the same device and sign-in, the same Dotway user, the same local user and
// the same state of Computer Use: turning that off and on again asks again.
type ScreenShareOwner struct {
	File        string // private file of the local user
	Window      bool   // one window instead of one display
	Device      string
	Actor       string
	ComputerUse int64  // revision of the owner's Computer Use switch
	Enrollment  string // of this sign-in of the device
}

// HeldScreenShare is a consent that the person has just given. It is good for
// one picture and must be closed soon.
type HeldScreenShare interface {
	Remembered() bool
	Close() error
}

// ScreenShares is implemented by a backend whose operating system lets the
// person choose the screen in a dialog of its own.
type ScreenShares interface {
	// ScreenShareRoute reports whether this call goes through that dialog.
	ScreenShareRoute(context.Context) bool
	// RememberedScreenShare reports a stored consent of exactly this owner. It
	// says nothing about whether the desktop will still accept it.
	RememberedScreenShare(ScreenShareOwner) (since time.Time, ok bool)
	// AskScreenShare opens the dialog of the operating system and waits for the
	// person. Nothing is granted before the dialog reports it.
	AskScreenShare(context.Context, ScreenShareOwner) (HeldScreenShare, error)
	// ForgetScreenShare deletes the consent here and in the desktop.
	ForgetScreenShare(context.Context, ScreenShareOwner) error
	// ForgetLeftovers asks the desktop again to delete what it could not delete when
	// the person took it back, because the screen was locked. It returns how many of
	// this state directory are left.
	ForgetLeftovers(ctx context.Context, stateDir string) int
}

type screenShareKey struct{}

type screenShareCall struct {
	owner ScreenShareOwner
	held  HeldScreenShare
}

// WithScreenShare tells the backend whose consent the picture of this call
// uses, and hands over the one just given, if any.
func WithScreenShare(ctx context.Context, owner ScreenShareOwner, held HeldScreenShare) context.Context {
	return context.WithValue(ctx, screenShareKey{}, screenShareCall{owner, held})
}

type screenShareKeptKey struct{}

// WithScreenShareKept lets a consent that the person gave without letting GNOME
// remember it serve every picture of this call. The caller closes it then.
func WithScreenShareKept(ctx context.Context) context.Context {
	return context.WithValue(ctx, screenShareKeptKey{}, true)
}

func screenShareKept(ctx context.Context) bool {
	kept, _ := ctx.Value(screenShareKeptKey{}).(bool)
	return kept
}

func requestedScreenShare(ctx context.Context) (screenShareCall, bool) {
	call, ok := ctx.Value(screenShareKey{}).(screenShareCall)
	return call, ok
}

// CaptureCurtain is implemented by a badge that the desktop cannot leave out of
// a picture. Conceal returns when the badge is off the screen.
type CaptureCurtain interface {
	Conceal(context.Context) error
	Reveal()
}

type captureCurtainKey struct{}

// WithCaptureCurtain hands the badge of this call to the backend.
func WithCaptureCurtain(ctx context.Context, lease ControlLease) context.Context {
	curtain, ok := lease.(CaptureCurtain)
	if !ok {
		return ctx
	}
	return context.WithValue(ctx, captureCurtainKey{}, curtain)
}

func requestedCurtain(ctx context.Context) CaptureCurtain {
	curtain, _ := ctx.Value(captureCurtainKey{}).(CaptureCurtain)
	return curtain
}
