package computer

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"strings"
	"time"
)

var (
	ErrUnavailable = errors.New("computer use is unavailable in this desktop session")
	// ErrSemanticStale means a native accessibility object disappeared while
	// a bounded read-only walk was in progress. Callers may reacquire the
	// exact authorized window, but must never treat missing security
	// properties as safe defaults.
	ErrSemanticStale = errors.New("semantic element is no longer available")
	// ErrCaptureInvalid distinguishes a failed native render from intentionally
	// black content and from an authorized policy mask.
	ErrCaptureInvalid = errors.New("CAPTURE_INVALID: native capture did not produce verified pixels")
	// ErrConsentRequired means the official OS capture/input API is available
	// only after the local user grants the OS-managed consent.
	ErrConsentRequired = errors.New("CONSENT_REQUIRED: operating-system consent is required")
	// ErrProtectedSurface means the OS is presenting a lock, login, UAC,
	// credential or other protected surface that Dotway must never bypass.
	ErrProtectedSurface = errors.New("PROTECTED_SURFACE: operating system blocked protected desktop capture")
	// ErrWindowChanging reports that the foreground window was destroyed,
	// replaced or briefly absent while it was being read, as happens when a
	// dialog closes. Callers that poll for a settled state retry it.
	ErrWindowChanging = errors.New("the foreground desktop window is changing")
	// ErrComputerUseDisabled: the request carried no Gateway grant, because
	// the device owner has not turned on Computer Use for this device.
	ErrComputerUseDisabled = errors.New("COMPUTER_USE_DISABLED: the device owner can turn on Computer Use for this device in the Dotway Portal")
)

const (
	MaxCapturePixels  = 32 << 20
	MaxClipboardBytes = 64 << 10
)

// Backend operates within the current user session and its OS permissions.
// Drawer creates one continuous pointer stroke. Implementations release the button even on cancellation.
type Drawer interface {
	Draw(context.Context, []image.Point) error
}

type Backend interface {
	CheckCaptureSession(context.Context) error
	Capture(context.Context, *image.Rectangle) (image.Image, error)
	ActiveWindow(context.Context) (Window, error)
	Displays(context.Context) ([]Display, error)
	Click(context.Context, image.Point, string, bool) error
	Type(context.Context, string, time.Duration) error
	ReadClipboard(context.Context) (string, error)
	WriteClipboard(context.Context, string) error
}

type Bounds struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

func BoundsOf(rect image.Rectangle) Bounds {
	return Bounds{X: rect.Min.X, Y: rect.Min.Y, Width: rect.Dx(), Height: rect.Dy()}
}

type Window struct {
	Bounds
	Title    string `json:"title"`
	WindowID string `json:"window_id,omitempty"`
	// Scope fields are not part of the frozen 013.1 window JSON. Contract v2
	// responses expose them through a separate scope-safe object.
	PID          int    `json:"-"`
	ProcessName  string `json:"-"`
	ScopeID      string `json:"-"`
	RootOwnerID  string `json:"-"`
	Controllable bool   `json:"-"`
	Elevated     bool   `json:"-"`
	// ShellSurface identifies verified OS desktop chrome: the taskbar and the
	// desktop with its icons.
	ShellSurface bool `json:"-"`
	// Refusal is why a window is not controllable, one of the Refused values.
	Refusal string `json:"-"`
	// Paired by the backend with the AX identity. Never a wire selector.
	cgNumber uint32
}

// ScopeIdentity derives an Agent-process scoped application identity from
// stable process facts (for example the executable path).
func ScopeIdentity(parts ...string) string {
	return windowIdentity(append([]string{"scope"}, parts...)...)
}

// A correlation hint for the currently observed window, scoped to this Agent
// process. It is not an OS handle, authorization token, or target selector.
var windowIdentityKey = func() [32]byte {
	var key [32]byte
	_, _ = rand.Read(key[:])
	return key
}()

func windowIdentity(parts ...string) string {
	mac := hmac.New(sha256.New, windowIdentityKey[:])
	_, _ = mac.Write([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

type Display struct {
	Bounds
	ID      string `json:"id"`
	Primary bool   `json:"primary"`
}

func CaptureSize(rect image.Rectangle) (int, int) {
	w, h := rect.Dx(), rect.Dy()
	if w*900 > h*1440 && w > 1440 {
		return 1440, max(1, h*1440/w)
	}
	if h > 900 {
		return max(1, w*900/h), 900
	}
	return w, h
}

func wait(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
