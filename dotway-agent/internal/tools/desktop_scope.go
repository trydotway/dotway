package tools

import (
	"context"
	"errors"
	"fmt"
	"image"

	"dotway.dev/agent/internal/computer"
)

type desktopGrants interface {
	Allows(string) bool
	Generation() uint64
}

func (v *visionRuntime) scoped(ctx context.Context) bool {
	v2, _ := ctx.Value(desktopV2ScopeKey{}).(bool)
	return v.scopes != nil && (v2 || !v.legacyDesktop)
}

type desktopV2ScopeKey struct{}

type desktopFullDisplayKey struct{}

func withFullDisplayCapture(ctx context.Context) context.Context {
	return context.WithValue(ctx, desktopFullDisplayKey{}, true)
}

func fullDisplayCapture(ctx context.Context) bool {
	full, _ := ctx.Value(desktopFullDisplayKey{}).(bool)
	return full
}

// A request-local predicate only narrows an existing device grant. Bound
// contract-2 captures, settle samples and region verification all inherit it.
type desktopCaptureFilterKey struct{}

func (v *visionRuntime) checkScope(ctx context.Context, w computer.Window) error {
	if !v.scoped(ctx) {
		return nil
	}
	if _, ok := v.backend.(computer.ScopeIdentityDesktop); !ok {
		return fmt.Errorf("%w: scoped Computer Use identity is unavailable on this desktop", computer.ErrUnavailable)
	}
	if !w.Controllable || w.ScopeID == "" {
		return computer.Refused(w)
	}
	if !v.scopes.Allows(w.ScopeID) {
		return computer.ErrScopeDenied
	}
	return nil
}

func (v *visionRuntime) scopedForeground(ctx context.Context) (computer.Window, error) {
	w, err := v.backend.ActiveWindow(ctx)
	if err != nil {
		return w, err
	}
	return w, v.checkScope(ctx, w)
}

func (v *visionRuntime) checkScopedPointer(ctx context.Context, w computer.Window, p image.Point) error {
	if !v.scoped(ctx) {
		return nil
	}
	if !desktopPointWithinWindow(p, &w) {
		return errOutsideScopedWindow
	}
	displays, err := v.backend.Displays(ctx)
	if err != nil {
		return err
	}
	if len(displays) == 0 {
		return fmt.Errorf("%w: active display geometry is unavailable", computer.ErrUnavailable)
	}
	if !pointOnDesktopDisplay(displays, p) {
		return errOutsideDisplay
	}
	backend, ok := v.backend.(computer.ScopeIdentityDesktop)
	if !ok {
		return computer.ErrUnavailable
	}
	hit, err := backend.WindowAt(ctx, p)
	if err != nil {
		return err
	}
	if err := v.checkScope(ctx, hit); err != nil {
		return err
	}
	if hit.ScopeID != w.ScopeID || !computer.SameInputSurface(w, hit) {
		return computer.ErrScopeDenied
	}
	return nil
}

var errOutsideScopedWindow = errors.New("pointer is outside the in-scope foreground window; use activate")
var errOutsideDisplay = errors.New("pointer does not land on an active display")

func pointOnDesktopDisplay(displays []computer.Display, point image.Point) bool {
	for _, display := range displays {
		if display.Width <= 0 || display.Height <= 0 {
			continue
		}
		// Compare signed origins before subtraction. An unsigned difference
		// represents the full distance without overflowing a signed int.
		if point.X < display.X || point.Y < display.Y {
			continue
		}
		dx := uint64(point.X) - uint64(display.X)
		dy := uint64(point.Y) - uint64(display.Y)
		if dx < uint64(display.Width) && dy < uint64(display.Height) {
			return true
		}
	}
	return false
}

func (v *visionRuntime) inputContext(ctx context.Context, expected computer.Window) context.Context {
	return v.checkedInput(ctx, expected, false)
}

// strokeContext is for one press that is held along a path. The window that
// takes the press keeps it to the end, also when the press was on its title bar
// and it moves along.
func (v *visionRuntime) strokeContext(ctx context.Context, expected computer.Window) context.Context {
	return v.checkedInput(ctx, expected, true)
}

func (v *visionRuntime) checkedInput(ctx context.Context, expected computer.Window, stroke bool) context.Context {
	if !v.scoped(ctx) {
		return ctx
	}
	return computer.WithInputCheck(ctx, func(ctx context.Context, p *image.Point) error {
		return v.checkInputNow(ctx, expected, p, stroke)
	})
}

func (v *visionRuntime) checkInputNow(ctx context.Context, expected computer.Window, p *image.Point, stroke bool) error {
	current, err := v.scopedForeground(ctx)
	if err != nil {
		return err
	}
	if current.ScopeID != expected.ScopeID || current.WindowID != expected.WindowID {
		return errDesktopFocusChanged
	}
	if p == nil {
		return nil
	}
	if current.Bounds == expected.Bounds {
		return v.checkScopedPointer(ctx, current, *p)
	}
	if !stroke || current.Width != expected.Width || current.Height != expected.Height {
		return errDesktopFocusChanged
	}
	displays, err := v.backend.Displays(ctx)
	if err != nil {
		return err
	}
	if !pointOnDesktopDisplay(displays, *p) {
		return errOutsideDisplay
	}
	return nil
}

func (v *visionRuntime) rawInputContext(ctx context.Context, point *image.Point) (context.Context, error) {
	if !v.scoped(ctx) {
		return ctx, nil
	}
	w, err := v.scopedForeground(ctx)
	if err != nil {
		return ctx, err
	}
	if point != nil {
		if err := v.checkScopedPointer(ctx, w, *point); err != nil {
			return ctx, err
		}
	}
	return v.inputContext(ctx, w), nil
}

func (v *visionRuntime) capturePixels(ctx context.Context, region *image.Rectangle, native bool) (image.Image, error) {
	ctx = computer.WithToolObservation(ctx)
	if fullDisplayCapture(ctx) {
		if err := v.backend.CheckCaptureSession(ctx); err != nil {
			return nil, err
		}
		if native {
			if nc, ok := v.backend.(computer.NativeCapturer); ok {
				return nc.CaptureNative(ctx, region)
			}
		}
		return v.backend.Capture(ctx, region)
	}
	if v.scoped(ctx) {
		// Preserve the native reason for headless, detached or locked sessions.
		if err := v.backend.CheckCaptureSession(ctx); err != nil {
			return nil, err
		}
		scoped, ok := v.backend.(computer.ScopedDesktop)
		if !ok {
			return nil, fmt.Errorf("%w: scoped capture is unavailable on this desktop", computer.ErrUnavailable)
		}
		if region == nil {
			rect := v.virtualDesktopRect(ctx)
			if rect.Empty() {
				return nil, computer.ErrUnavailable
			}
			region = &rect
		}
		generation := v.scopes.Generation()
		within, _ := ctx.Value(desktopCaptureFilterKey{}).(func(computer.Window) bool)
		im, err := scoped.CaptureScoped(ctx, *region, func(w computer.Window) bool {
			return v.checkScope(ctx, w) == nil && (within == nil || within(w))
		})
		if err != nil {
			return nil, err
		}
		if generation != v.scopes.Generation() {
			return nil, computer.ErrScopeDenied
		}
		return im, nil
	}
	if v.udr != nil {
		capture, _ := v.udr.UDRFeatures()
		if capture {
			if native {
				return v.udr.CaptureNative(ctx, region)
			}
			return v.udr.Capture(ctx, region)
		}
	}
	if native {
		if nc, ok := v.backend.(computer.NativeCapturer); ok {
			return nc.CaptureNative(ctx, region)
		}
	}
	return v.backend.Capture(ctx, region)
}

func desktopScopeCode(err error, fallback string) string {
	switch {
	case errors.Is(err, computer.ErrComputerUseDisabled):
		return "COMPUTER_USE_DISABLED"
	case errors.Is(err, computer.ErrScopeDenied):
		return "SCOPE_DENIED"
	case errors.Is(err, computer.ErrUncontrollableWindow):
		return "UNCONTROLLABLE_WINDOW"
	case errors.Is(err, computer.ErrWorkWindow):
		return "NOT_IN_BACKGROUND"
	case errors.Is(err, errStaleSemantic):
		return "STALE_ELEMENT"
	case errors.Is(err, errOutsideScopedWindow), errors.Is(err, errOutsideDisplay):
		return "TARGET_OUTSIDE_WINDOW"
	case errors.Is(err, computer.ErrCaptureInvalid):
		return "CAPTURE_INVALID"
	case errors.Is(err, computer.ErrConsentRequired):
		return "CONSENT_REQUIRED"
	case errors.Is(err, computer.ErrProtectedSurface):
		return "PROTECTED_SURFACE"
	case errors.Is(err, computer.ErrUnavailable):
		return "UNAVAILABLE"
	case errors.Is(err, computer.ErrAppAmbiguous):
		return "APP_AMBIGUOUS"
	case errors.Is(err, computer.ErrAppUnverifiable):
		return "APP_UNVERIFIABLE"
	default:
		return fallback
	}
}
