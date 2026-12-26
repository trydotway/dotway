package computer

import (
	"context"
	"encoding/binary"
	"errors"
	"image"
)

// NativeRouteReport names the route that produced the pixels of one native
// capture. FallbackReason is empty when the preferred route was used.
type NativeRouteReport struct {
	Backend        string
	FallbackReason string
}

// NativeCaptureReporter is a NativeCapturer that also reports which native
// route served the request, so receipts and evidence never have to assume it.
type NativeCaptureReporter interface {
	CaptureNativeReport(context.Context, *image.Rectangle) (image.Image, NativeRouteReport, error)
}

// CaptureProtectionReporter reports whether the application asked the OS to
// withhold the pixels of a visible surface. A capture of such a surface is
// black, which must not be returned as an ordinary image.
type CaptureProtectionReporter interface {
	WindowCaptureProtected(context.Context, Window) (bool, error)
}

// Reasons why a display/region request was read through the same-session
// compatibility route instead of the preferred one.
const (
	FallbackNoNewPresent      = "no_new_present"
	FallbackOutputUnavailable = "output_unavailable"
	FallbackBackendFailed     = "backend_unavailable"
)

// errCaptureOutput reports that no single native output covers the region.
var errCaptureOutput = errors.New("region is not covered by one native output")

// errNoNewPresent reports that the display has not changed since the previous
// acquisition. It carries no pixels: the caller reads the current desktop
// through an equivalent same-scope route and never replays an older frame.
var errNoNewPresent = errors.New("the display has no newer frame")

// displayFallbackReason decides whether a failed display/region capture may be
// read again through the compatibility route for exactly the same region.
// Cancellation, protected content, denied scope and a changed desktop are
// final: another route must not be used to get around them.
func displayFallbackReason(err error) (string, bool) {
	switch {
	case err == nil,
		errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, ErrProtectedSurface), errors.Is(err, ErrUncontrollableWindow),
		errors.Is(err, ErrScopeDenied), errors.Is(err, ErrWindowChanging),
		errors.Is(err, ErrComputerUseDisabled):
		return "", false
	case errors.Is(err, errNoNewPresent):
		return FallbackNoNewPresent, true
	case errors.Is(err, errCaptureOutput):
		return FallbackOutputUnavailable, true
	case errors.Is(err, ErrUnavailable):
		return FallbackBackendFailed, true
	default:
		return "", false
	}
}

// copyBGRAOpaque converts one row of BGRX/BGRA pixels to opaque RGBA.
func copyBGRAOpaque(dst, src []byte) {
	n := min(len(dst), len(src)) &^ 3
	dst, src = dst[:n], src[:n]
	for i := 0; i+4 <= n; i += 4 {
		v := binary.LittleEndian.Uint32(src[i:])
		binary.LittleEndian.PutUint32(dst[i:], v&0x0000ff00|v>>16&0xff|v&0xff<<16|0xff000000)
	}
}
