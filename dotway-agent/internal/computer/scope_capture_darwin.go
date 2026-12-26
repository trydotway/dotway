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
	"unsafe"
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
	// CGWindowList is front-to-back. The first containing surface owns the
	// point; never skip a foreign/system surface to reach an approved window
	// behind it.
	for _, item := range items {
		if !p.In(item.bounds) {
			continue
		}
		w, err := q.windowFromCG(item)
		if err != nil || !w.Controllable {
			return Window{}, ErrUncontrollableWindow
		}
		return w, nil
	}
	return Window{}, ErrScopeDenied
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
	if !useSCK && (q.captureWindows == nil || q.numberCreate == nil || q.arrayCreate == nil) {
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
		covers = append(covers, visible)
		layer := scopeLayer{rect: visible}

		w, err := q.windowFromCG(item)
		if err == nil && w.Controllable && allow(w) {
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
		} else if showShell && darwinShellSurface(q.processPath(item.pid), int(item.layer), int(item.pid), os.Getpid()) {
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
		WindowID:     windowIdentity("darwin-cg", strconv.Itoa(int(item.pid)), strconv.FormatUint(uint64(item.number), 10), strings.ToLower(bundleID)),
		RootOwnerID:  windowIdentity("darwin-app", strconv.Itoa(int(item.pid)), path, strings.ToLower(bundleID)),
		ScopeID:      DarwinAppScopeID(bundleID),
		PID:          int(item.pid),
		ProcessName:  filepath.Base(path),
		Controllable: item.pid != int32(os.Getpid()) && !protectedDarwinProcess(path),
	}, nil
}

func (q *quartzAPI) captureCGWindow(ctx context.Context, windowID uint32, rect image.Rectangle) (image.Image, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	request := cgRect{
		Origin: cgPoint{X: float64(rect.Min.X), Y: float64(rect.Min.Y)},
		Size:   cgSize{Width: float64(rect.Dx()), Height: float64(rect.Dy())},
	}
	imageOptions := uint32(cgWindowImageBoundsIgnoreFraming | cgWindowImageShouldBeOpaque | cgWindowImageNominalResolution)
	id := int64(windowID)
	number := q.numberCreate(0, cfNumberSInt64Type, unsafe.Pointer(&id))
	if number == 0 {
		return nil, fmt.Errorf("%w: could not encode the macOS window id", ErrUnavailable)
	}
	defer q.release(number)
	value := number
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
