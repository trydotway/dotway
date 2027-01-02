package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

func (quartzDesktop) WindowAt(ctx context.Context, p image.Point) (Window, error) {
	q, err := beginQuartz(ctx)
	if err != nil {
		return Window{}, err
	}
	items, err := q.cgWindowInfoOptions(ctx, cgWindowListOnScreenOnly|cgWindowListExcludeDesktopElements)
	if err != nil {
		return Window{}, err
	}
	// Never skip a foreign/system surface that takes the click to reach an
	// approved window behind it.
	item, ok := ownerOfPoint(items, q.windowTakingPoint(p), p)
	if !ok {
		return Window{}, ErrScopeDenied
	}
	w, err := q.windowFromCG(item)
	if err != nil || !w.Controllable {
		return Window{}, ErrUncontrollableWindow
	}
	return w, nil
}

func (quartzDesktop) CaptureScoped(ctx context.Context, region image.Rectangle, allow func(Window) bool) (image.Image, error) {
	if allow == nil {
		return nil, ErrScopeDenied
	}
	q, err := beginQuartz(ctx)
	if err != nil {
		return nil, err
	}
	if err := q.checkScreenCapturePermission(); err != nil {
		return nil, err
	}
	useSCK := sckWindowCaptureEnabled() && screenCaptureKitAvailable()
	if !useSCK && (q.captureWindows == nil || q.arrayCreate == nil) {
		return nil, fmt.Errorf("%w: this macOS version requires a ScreenCaptureKit scoped adapter", ErrUnavailable)
	}
	_, desktop, err := q.displays()
	if err != nil {
		return nil, err
	}
	if region.Empty() || !region.In(desktop) || int64(region.Dx())*int64(region.Dy()) > MaxCapturePixels {
		return nil, errors.New("capture region is outside supported desktop bounds")
	}

	showShell := shellSurfacesVisible(ctx)
	options := uint32(cgWindowListOnScreenOnly | cgWindowListExcludeDesktopElements)
	if showShell {
		// The desktop picture and Finder's desktop-icon layer are desktop
		// elements; list them only when the owner chose to show them.
		options = cgWindowListOnScreenOnly
	}
	before, err := q.cgWindowInfoOptions(ctx, options)
	if err != nil {
		return nil, err
	}
	// A rectangle can contain another Safari window, even under a
	// single-app grant. For window observations ask for just the AX match.
	// Never substitute an overlay, a sibling, the shell or the desktop.
	if target, pin := ctx.Value(captureWindowKey{}).(Window); pin {
		item, err := captureSurface(before, target)
		if err != nil {
			return nil, err
		}
		if !darwinBoundsClose(item.bounds, image.Rect(target.X, target.Y, target.X+target.Width, target.Y+target.Height)) {
			return nil, ErrWindowChanging
		}
		visible := item.bounds.Intersect(region)
		if visible.Empty() {
			return nil, ErrWindowChanging
		}
		check := func() bool {
			w, err := q.windowFromCG(item)
			return err == nil && w.Controllable && SameInputSurface(target, w) && w.RootOwnerID == target.RootOwnerID && allow(w)
		}
		if !check() {
			return nil, ErrScopeDenied
		}
		layer := scopeLayer{rect: visible}
		if useSCK {
			layer.pixels, err = q.captureSCKWindow(ctx, item.number, item.bounds, visible)
		} else {
			layer.pixels, err = q.captureCGWindow(ctx, item.number, visible)
		}
		if err != nil {
			return nil, err
		}
		after, err := q.cgWindowInfoOptions(ctx, options)
		if err != nil {
			return nil, err
		}
		current, err := captureSurface(after, target)
		if err != nil || current != item {
			return nil, ErrWindowChanging
		}
		if !check() {
			return nil, ErrScopeDenied
		}
		layers := []scopeLayer{layer}
		recordCapture(ctx, region, layers)
		return compositeScoped(region, layers), ctx.Err()
	}
	layers := make([]scopeLayer, 0, len(before))
	rendered := make([]Window, 0, 16)
	covers := make([]image.Rectangle, 0, len(before))
	totalPixels := int64(region.Dx()) * int64(region.Dy())

	// CGWindowListCopyWindowInfo is front-to-back. Record every visible
	// surface as an opaque layer, but obtain pixels only for an approved app.
	for _, item := range before {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		visible := item.bounds.Intersect(region)
		if visible.Empty() || scopeLayerHidden(item.bounds, region, covers) {
			continue
		}
		w, err := q.windowFromCG(item)
		allowed := err == nil && w.Controllable && allow(w)
		shell := !allowed && showShell && darwinShellSurface(q.processPath(item.pid), int(item.layer), int(item.pid), os.Getpid())
		if size := int64(visible.Dx()) * int64(visible.Dy()); clearOverlay(item, visible, region, q.processPath(item.pid)) && size <= int64(MaxCapturePixels)-totalPixels {
			totalPixels += size
			if parts, err := q.overlayLayers(ctx, item, visible, useSCK, allowed || shell); err == nil {
				for _, part := range parts {
					covers, layers = append(covers, part.rect), append(layers, part)
				}
				if allowed {
					rendered = append(rendered, w)
				}
				continue
			} else if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		covers = append(covers, visible)
		layer := scopeLayer{rect: visible}

		if allowed {
			pixels := int64(visible.Dx()) * int64(visible.Dy())
			if pixels > int64(MaxCapturePixels)-totalPixels {
				return nil, fmt.Errorf("%w: scoped macOS window pixels exceed the capture limit", ErrUnavailable)
			}
			totalPixels += pixels
			if useSCK {
				layer.pixels, err = q.captureSCKWindow(ctx, item.number, item.bounds, visible)
			} else {
				layer.pixels, err = q.captureCGWindow(ctx, item.number, visible)
			}
			if err != nil {
				return nil, err
			}
			rendered = append(rendered, w)
		} else if shell {
			// Owner-enabled Dock / desktop picture / desktop icons. They stay
			// uncontrollable; a render failure keeps them masked.
			pixels := int64(visible.Dx()) * int64(visible.Dy())
			if pixels <= int64(MaxCapturePixels)-totalPixels {
				totalPixels += pixels
				var shellPixels image.Image
				var shellErr error
				if useSCK {
					shellPixels, shellErr = q.captureSCKWindow(ctx, item.number, item.bounds, visible)
				} else {
					shellPixels, shellErr = q.captureCGWindow(ctx, item.number, visible)
				}
				if shellErr == nil {
					layer.pixels = shellPixels
				}
			}
		}
		layers = append(layers, layer)
	}

	after, err := q.cgWindowInfoOptions(ctx, options)
	if err != nil {
		return nil, err
	}
	if !sameDarwinCGStack(before, after) {
		return nil, fmt.Errorf("%w: macOS window stack changed during scoped capture; observe again", ErrWindowChanging)
	}
	for _, w := range rendered {
		if !allow(w) {
			return nil, ErrScopeDenied
		}
	}
	recordCapture(ctx, region, layers)
	return compositeScoped(region, layers), ctx.Err()
}

func (q *quartzAPI) windowFromCG(item darwinCGWindow) (Window, error) {
	if item.pid <= 0 || item.number == 0 || item.bounds.Empty() {
		return Window{}, ErrUncontrollableWindow
	}
	path := q.processPath(item.pid)
	if path == "" {
		return Window{}, ErrUncontrollableWindow
	}
	bundleID, err := q.runningAppBundleID(item.pid)
	if err != nil {
		return Window{}, ErrAppUnverifiable
	}
	return Window{
		Bounds:       BoundsOf(item.bounds),
		Title:        item.title,
		cgNumber:     item.number,
		WindowID:     windowIdentity("darwin-cg", strconv.Itoa(int(item.pid)), strconv.FormatUint(uint64(item.number), 10), strings.ToLower(bundleID)),
		RootOwnerID:  windowIdentity("darwin-app", strconv.Itoa(int(item.pid)), path, strings.ToLower(bundleID)),
		ScopeID:      DarwinAppScopeID(bundleID),
		PID:          int(item.pid),
		ProcessName:  filepath.Base(path),
		Controllable: item.pid != int32(os.Getpid()) && !protectedDarwinProcess(path),
	}, nil
}

// overlayLayers looks where a large overlay really covers something. Its pixels
// leave this function only when show is set, otherwise just the covered places.
func (q *quartzAPI) overlayLayers(ctx context.Context, item darwinCGWindow, visible image.Rectangle, useSCK, show bool) ([]scopeLayer, error) {
	var picture image.Image
	var err error
	if useSCK {
		picture, err = q.captureSCKWindow(ctx, item.number, item.bounds, visible)
	} else {
		picture, err = q.captureCGWindowOptions(ctx, item.number, visible, cgWindowImageBoundsIgnoreFraming|cgWindowImageNominalResolution)
	}
	if err != nil {
		return nil, err
	}
	pixels, ok := picture.(*image.RGBA)
	if !ok {
		return nil, ErrUnavailable
	}
	var layers []scopeLayer
	for _, part := range coveredParts(pixels) {
		layer := scopeLayer{rect: part.Sub(pixels.Rect.Min).Add(visible.Min)}
		if show {
			layer.pixels = pixels.SubImage(part)
		}
		layers = append(layers, layer)
	}
	return layers, nil
}

func (q *quartzAPI) captureCGWindow(ctx context.Context, windowID uint32, rect image.Rectangle) (image.Image, error) {
	return q.captureCGWindowOptions(ctx, windowID, rect, cgWindowImageBoundsIgnoreFraming|cgWindowImageShouldBeOpaque|cgWindowImageNominalResolution)
}

func (q *quartzAPI) captureCGWindowOptions(ctx context.Context, windowID uint32, rect image.Rectangle, imageOptions uint32) (image.Image, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	request := cgRect{
		Origin: cgPoint{X: float64(rect.Min.X), Y: float64(rect.Min.Y)},
		Size:   cgSize{Width: float64(rect.Dx()), Height: float64(rect.Dy())},
	}
	// The array holds the window ids themselves, not CFNumbers, and therefore
	// has no callbacks. macOS takes a CFNumber for an unknown window.
	value := uintptr(windowID)
	windows := q.arrayCreate(0, &value, 1, 0)
	if windows == 0 {
		return nil, fmt.Errorf("%w: could not create an isolated macOS window list", ErrUnavailable)
	}
	defer q.release(windows)
	screenshot := q.captureWindows(request, windows, imageOptions)
	if screenshot == 0 {
		return nil, fmt.Errorf("%w: macOS returned no isolated window image", ErrUnavailable)
	}
	defer q.release(screenshot)
	return q.cgImageRGBA(ctx, screenshot, rect.Dx(), rect.Dy())
}

func (q *quartzAPI) cgImageRGBA(ctx context.Context, screenshot uintptr, width, height int) (image.Image, error) {
	if screenshot == 0 || width <= 0 || height <= 0 || int64(width)*int64(height) > MaxCapturePixels {
		return nil, ErrUnavailable
	}
	out := image.NewRGBA(image.Rect(0, 0, width, height))
	rgb := q.makeSRGBColorSpace()
	if rgb == 0 {
		return nil, errors.New("could not create macOS capture color space")
	}
	defer q.release(rgb)

	var pin runtime.Pinner
	pin.Pin(&out.Pix[0])
	defer pin.Unpin()
	native := q.makeBitmap(&out.Pix[0], uintptr(width), uintptr(height), 8, uintptr(out.Stride), rgb, 4<<12|1)
	if native == 0 {
		return nil, errors.New("could not create macOS capture bitmap")
	}
	defer q.release(native)
	q.drawImage(native, cgRect{Size: cgSize{Width: float64(width), Height: float64(height)}}, screenshot)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func sameDarwinCGStack(a, b []darwinCGWindow) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].number != b[i].number || a[i].pid != b[i].pid || a[i].layer != b[i].layer || a[i].bounds != b[i].bounds {
			return false
		}
	}
	return true
}

var _ ScopedDesktop = quartzDesktop{}
