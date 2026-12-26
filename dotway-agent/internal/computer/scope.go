package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"time"
)

var (
	ErrInputNotSent         = errors.New("native input was blocked before dispatch")
	ErrScopeDenied          = errors.New("SCOPE_DENIED: the target is outside the Computer Use scope (Dotway itself and other programs outside of it stay protected)")
	ErrUncontrollableWindow = errors.New("UNCONTROLLABLE_WINDOW: the secure, elevated or unidentified window cannot be controlled")
)

// ScopeIdentityDesktop supplies OS window identity/hit-testing without
// implying that isolated capture is available.
type ScopeIdentityDesktop interface {
	WindowAt(context.Context, image.Point) (Window, error)
}

// ScopedDesktop adds isolated scoped pixels. CaptureScoped must never fall back
// to a capture of the composited desktop.
type ScopedDesktop interface {
	ScopeIdentityDesktop
	CaptureScoped(context.Context, image.Rectangle, func(Window) bool) (image.Image, error)
}

// CaptureFeatureReporter reports the native capture/change-notification path
// actually available in the current graphical session without reading pixels.
type CaptureFeatureReporter interface {
	CaptureFeatures(context.Context) (captureBackend, damageSignal string)
}

// DisplayCaptureBackendReporter reports the display/region pixel-acquisition
// backend that CaptureNative will prefer in the current authorized session.
// It must not acquire pixels, request consent or spawn an external process.
type DisplayCaptureBackendReporter interface {
	DisplayCaptureBackend(context.Context) string
}

// NativeCaptureCloser releases process-local native capture sessions/caches.
// The capture worker calls this on topology/session reset and shutdown.
type NativeCaptureCloser interface {
	CloseNativeCapture()
}

// ConsentStatusReporter exposes local OS consent prerequisites without
// requesting, granting or changing consent. It is advisory capability state.
type ConsentStatusReporter interface {
	ConsentStatus(context.Context) ConsentStatus
}

type ConsentStatus struct {
	Platform             string
	State                string
	Desktop              string
	PortalService        string
	ScreenCastVersion    uint32
	RemoteDesktopVersion uint32
	QualifiedTargetKinds []string
	ScreenCapturePortal  bool
	InputPortal          bool
	Reason               string
}

// PortalCaptureTarget is a sanitized, session-local target selected through a
// compositor-authorized portal. ID is private to the worker/backend and must
// never be exposed as a public permission-bearing OS handle.
type PortalCaptureTarget struct {
	ID         string
	Kind       string
	Bounds     Bounds
	SourceType uint32
}

// PortalCaptureGrant owns a compositor-authorized target/session without
// polling or acquiring pixels in the background. Capture returns exactly one
// frame per call; Close must revoke local ownership and release portal/Fd state.
type PortalCaptureGrant interface {
	Target() PortalCaptureTarget
	Capture(context.Context) (image.Image, error)
	Close(context.Context) error
}

// PortalCapturer is implemented only by backends that can obtain an explicit
// user-authorized portal target. Opening a grant may show the OS consent UI.
type PortalCapturer interface {
	OpenPortalCapture(context.Context) (PortalCaptureGrant, error)
}

// DamageWatch is a bounded native change-notification session kept only for
// one settle operation. A false result is never proof of stability; callers
// still verify with a scoped capture/hash.
type DamageWatch interface {
	Wait(context.Context, time.Duration) (bool, error)
	Signal() string
	Close() error
}

// DamageWatchProvider opens one watcher for an already verified native window.
// Providers must not keep capturing after Close returns.
type DamageWatchProvider interface {
	StartDamageWatch(context.Context, Window) (DamageWatch, error)
}

// DamageWaiter is the older per-wait early-wake signal used by XDamage. A
// false result is never proof of stability; callers still verify by hash.
type DamageWaiter interface {
	WaitForDamage(context.Context, Window, time.Duration) (bool, error)
}

// ScopedApps verifies the actual target prior to any focus change or launch.
type ScopedApps interface {
	ActivateScoped(context.Context, AppTarget, func(Window) error) (Window, error)
	OpenScoped(context.Context, string, func(string) bool) (string, error)
}

// PackagedApps opens an application that the system installs as a package, like
// Notepad, Paint and Calculator on Windows. There is no executable to start; its
// window is known by the app ID the system gave its process. With launch false
// only an open window counts. The bool tells whether the application was
// launched, also when an error follows.
type PackagedApps interface {
	OpenPackaged(ctx context.Context, app string, launch bool, authorize func(Window) error) (Window, bool, error)
}

// WindowLister enumerates visible top-level application windows, topmost
// first, with the same identities ActivateScoped accepts as window_id. It
// never changes focus or sends input.
type WindowLister interface {
	ListWindows(context.Context) ([]Window, error)
}

// scopeLayer holds isolated window pixels aligned with the window rectangle.
// A layer without pixels is fully masked, including any lower layers it covers.
// masked lists the parts of a rendered window that policy painted black.
type scopeLayer struct {
	rect   image.Rectangle
	pixels image.Image
	masked []image.Rectangle
}

// scopedCaptureBound caps one scoped render: PrintWindow is synchronous and
// the rendering application can hang.
const scopedCaptureBound = 700 * time.Millisecond

// scopedCaptureTimeout keeps the caller's own deadline or cancellation as is,
// but reports the internal render bound as a transient changing window. A
// bare DeadlineExceeded was read as the batch deadline and turned a dispatched
// key (Office KeyTips appearing) into DEADLINE_EXCEEDED/outcome_unknown.
func scopedCaptureTimeout(parent, bounded context.Context) error {
	if err := parent.Err(); err != nil {
		return err
	}
	if bounded.Err() == nil {
		return nil
	}
	return fmt.Errorf("%w: scoped capture did not finish within %v; observe again", ErrWindowChanging, scopedCaptureBound)
}

// scopeLayerHidden reports whether the part of rect inside region is fully
// covered by one layer above it. compositeScoped paints every layer opaquely
// (rendered pixels or the black foreign mask, both draw.Src), so a covered
// layer cannot change the frame: skipping its render is output-identical and
// avoids PrintWindow on stacked maximized windows of the same app.
func scopeLayerHidden(rect, region image.Rectangle, above []image.Rectangle) bool {
	visible := rect.Intersect(region)
	if visible.Empty() {
		return true
	}
	for _, cover := range above {
		if visible.In(cover) {
			return true
		}
	}
	return false
}

func compositeScoped(rect image.Rectangle, layers []scopeLayer) image.Image {
	out := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	draw.Draw(out, out.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	for i := len(layers) - 1; i >= 0; i-- {
		layer := layers[i]
		visible := layer.rect.Intersect(rect)
		if visible.Empty() {
			continue
		}
		dst := visible.Sub(rect.Min)
		if layer.pixels == nil {
			draw.Draw(out, dst, image.NewUniform(color.Black), image.Point{}, draw.Src)
			continue
		}
		src := layer.pixels.Bounds().Min.Add(visible.Min.Sub(layer.rect.Min))
		draw.Draw(out, dst, layer.pixels, src, draw.Src)
	}
	return out
}

type inputCheckKey struct{}

// WithInputCheck lets a native backend repeat the same check immediately
// before dispatch and between effects in long-running actions.
func WithInputCheck(ctx context.Context, check func(context.Context, *image.Point) error) context.Context {
	return context.WithValue(ctx, inputCheckKey{}, check)
}

func checkInput(ctx context.Context, point *image.Point) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if check, ok := ctx.Value(inputCheckKey{}).(func(context.Context, *image.Point) error); ok {
		return check(ctx, point)
	}
	return nil
}

func checkInitialInput(ctx context.Context, point *image.Point) error {
	if err := checkInput(ctx, point); err != nil {
		return fmt.Errorf("%w: %w", ErrInputNotSent, err)
	}
	return nil
}

type PointerController interface {
	Move(context.Context, image.Point) error
	Scroll(context.Context, image.Point, int, int) error
}

type ClickController interface {
	ClickWithOptions(context.Context, image.Point, string, int, Modifier) error
}

type dragHoldKey struct{}

func WithDragHold(ctx context.Context, hold time.Duration) context.Context {
	return context.WithValue(ctx, dragHoldKey{}, hold)
}

func requestedDragHold(ctx context.Context, fallback time.Duration) time.Duration {
	if hold, ok := ctx.Value(dragHoldKey{}).(time.Duration); ok {
		return hold
	}
	return fallback
}
