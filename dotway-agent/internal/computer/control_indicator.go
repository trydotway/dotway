package computer

import (
	"context"
	"errors"
	"sync/atomic"
)

// ControlMode is the local, user-visible state of an authorized Computer Use
// lease. It intentionally contains no task text, window title, actor identity
// or other remote content.
type ControlMode string

type toolObservationKey struct{}

// WithToolObservation distinguishes tool output from ordinary OS recordings.
func WithToolObservation(ctx context.Context) context.Context {
	return context.WithValue(ctx, toolObservationKey{}, true)
}

const (
	ControlStandby     ControlMode = "standby" // presentation only, never valid for BeginControl
	ControlObserving   ControlMode = "observing"
	ControlControlling ControlMode = "controlling"
)

var ErrLocalStop = errors.New("LOCAL_STOP: Computer Use was stopped locally on this device")

// ControlIndicatorRequest carries trusted local state plus an optional
// pre-validated TaskContext title. TaskTitle is presentation metadata only;
// it never changes authorization, scope or input capability. The native
// indicator must be visible before BeginControl returns successfully.
type ControlIndicatorRequest struct {
	Vietnamese *atomic.Bool
	Mode       ControlMode
	TaskTitle  string
	// Prompt is only created by the trusted local interaction handler.
	Prompt *PromptDecision
}

// ControlLease represents one bounded, locally visible Computer Use call.
// Stopped closes when the local user activates the indicator's stop control.
// Close must remove all windows, hotkeys and native resources.
type ControlLease interface {
	Stopped() <-chan struct{}
	Close() error
}

// TaskAwareLease is implemented by native indicators that can replace only
// the pre-validated presentation title while retaining the same local lease.
// UpdateTask must never recreate input/capture authority or change Stop.
type TaskAwareLease interface {
	ControlLease
	UpdateTask(context.Context, string) error
}

// PromptCollapseLease transitions an answered badge back to its compact local
// presentation. It never grants additional input or extends a lease.
type PromptCollapseLease interface {
	ControlLease
	CollapsePrompt(context.Context) error
}

// PromptCardLease puts the next card below a badge that is already on the
// screen, once the one before has its answer. aside leaves the middle of the
// display free for a dialog of the operating system.
type PromptCardLease interface {
	ControlLease
	ShowCard(ctx context.Context, card *PromptDecision, aside bool) error
}

// FocusLease is implemented by indicators that can come up as an ordinary
// window. The desktop gives such a window the keyboard, so the program that the
// AI typed into has lost it.
type FocusLease interface {
	ControlLease
	TookFocus() bool
}

// ControlIndicator is implemented by a native interactive-session backend.
// Headless backends intentionally do not implement it.
type ControlIndicator interface {
	BeginControl(context.Context, ControlIndicatorRequest) (ControlLease, error)
}

// StandbyIndicator retains only the local presentation. Each operation
// still has its own context, preflight, grant and native effect checks.
type StandbyIndicator interface {
	ControlLease
	PresentationCurrent(context.Context) bool
	Present(context.Context, ControlMode) error
	// Follow adopts the foreground window that a completed controlling
	// operation deliberately left (an activated app, a dialog it opened). It
	// returns false if that window is protected or on other monitors.
	Follow(context.Context) bool
}

// sameIndicatorScope keeps a waiting indicator with one application root. A
// move, a resize or an owned dialog stays inside it. Another application, an
// independent sibling document and every protected window do not.
func sameIndicatorScope(a, b Window) bool {
	if !a.Controllable || !b.Controllable || a.ScopeID == "" || a.ScopeID != b.ScopeID || a.WindowID == "" || b.WindowID == "" {
		return false
	}
	if a.RootOwnerID == "" || b.RootOwnerID == "" {
		return a.WindowID == b.WindowID
	}
	return a.RootOwnerID == b.RootOwnerID
}
