package computer

import (
	"context"
	"errors"
)

// ControlMode is the local, user-visible state of an authorized Computer Use
// lease. It intentionally contains no task text, window title, actor identity
// or other remote content.
type ControlMode string

const (
	ControlStandby     ControlMode = "standby" // presentation only, never valid for BeginControl
	ControlObserving   ControlMode = "observing"
	ControlControlling ControlMode = "controlling"
)

var ErrLocalStop = errors.New("LOCAL_STOP: Computer Use was stopped locally on this device")

// ControlIndicatorRequest contains only fixed-vocabulary local UI state. The
// native indicator must be visible before BeginControl returns successfully.
type ControlIndicatorRequest struct {
	Mode ControlMode
}

// ControlLease represents one bounded, locally visible Computer Use call.
// Stopped closes when the local user activates the indicator's stop control.
// Close must remove all windows, hotkeys and native resources.
type ControlLease interface {
	Stopped() <-chan struct{}
	Close() error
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
