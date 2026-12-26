package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	xd "golang.org/x/image/draw"
)

const (
	sckRequestTimeout          = 3 * time.Second
	sckDisplayCaptureQualified = false
	sckWindowCaptureQualified  = false
)

var (
	loadScreenCaptureKit = sync.OnceValues(func() (bool, error) {
		_, err := purego.Dlopen(
			"/System/Library/Frameworks/ScreenCaptureKit.framework/ScreenCaptureKit",
			purego.RTLD_LAZY|purego.RTLD_GLOBAL,
		)
		if err != nil {
			return false, nil
		}
		shareable := objc.ID(objc.GetClass("SCShareableContent"))
		filter := objc.ID(objc.GetClass("SCContentFilter"))
		config := objc.ID(objc.GetClass("SCStreamConfiguration"))
		manager := objc.ID(objc.GetClass("SCScreenshotManager"))
		if shareable == 0 || filter == 0 || config == 0 || manager == 0 {
			return false, nil
		}
		if !objc.Send[bool](shareable, objc.RegisterName("respondsToSelector:"),
			objc.RegisterName("getShareableContentExcludingDesktopWindows:onScreenWindowsOnly:completionHandler:")) {
			return false, nil
		}
		if !objc.Send[bool](manager, objc.RegisterName("respondsToSelector:"),
			objc.RegisterName("captureImageWithFilter:configuration:completionHandler:")) {
			return false, nil
		}
		if !objc.Send[bool](filter, objc.RegisterName("instancesRespondToSelector:"),
			objc.RegisterName("initWithDesktopIndependentWindow:")) {
			return false, nil
		}
		if !objc.Send[bool](filter, objc.RegisterName("instancesRespondToSelector:"),
			objc.RegisterName("initWithDisplay:excludingWindows:")) {
			return false, nil
		}
		return true, nil
	})
	sckRequestSlot = make(chan struct{}, 1)
)

func screenCaptureKitAvailable() bool {
	ok, err := loadScreenCaptureKit()
	return err == nil && ok
}

func sckDisplayCaptureEnabled() bool {
	return sckDisplayCaptureQualified || os.Getenv("DOTWAY_NATIVE_FIXTURE_SCK_DISPLAY") == "1"
}

func sckWindowCaptureEnabled() bool {
	return sckWindowCaptureQualified || os.Getenv("DOTWAY_NATIVE_FIXTURE_SCK_WINDOW") == "1"
}

// DisplayCaptureBackend reports the preferred macOS display pixel route
// without acquiring pixels or requesting consent. ScreenCaptureKit is primary
// once qualified; CoreGraphics/CGWindow remains the native compatibility path.
func (quartzDesktop) DisplayCaptureBackend(ctx context.Context) string {
	if ctx.Err() != nil {
		return "none"
	}
	if sckDisplayCaptureEnabled() && sckDisplayCaptureAvailable() {
		return "screencapturekit"
	}
	return "coregraphics_cgwindow"
}

func sckDisplayCaptureAvailable() bool {
	if !screenCaptureKitAvailable() {
		return false
	}
	content := objc.ID(objc.GetClass("SCShareableContent"))
	filter := objc.ID(objc.GetClass("SCContentFilter"))
	return content != 0 && filter != 0 &&
		objc.Send[bool](content, objc.RegisterName("respondsToSelector:"),
			objc.RegisterName("getShareableContentExcludingDesktopWindows:onScreenWindowsOnly:completionHandler:")) &&
		objc.Send[bool](filter, objc.RegisterName("instancesRespondToSelector:"),
			objc.RegisterName("initWithDisplay:excludingWindows:"))
}

func (quartzDesktop) CaptureFeatures(ctx context.Context) (string, string) {
	if ctx.Err() != nil {
		return "none", "none"
	}
	damage := "hash"
	if sckStreamStatusEnabled() && screenCaptureStreamAvailable() {
		damage = "scstream_status"
	}
	if (sckDisplayCaptureEnabled() && sckDisplayCaptureAvailable()) ||
		(sckWindowCaptureEnabled() && screenCaptureKitAvailable()) {
		return "screencapturekit", damage
	}
	q, err := beginQuartz(ctx)
	if err == nil && q.captureWindow != nil && q.captureWindows != nil && q.numberCreate != nil && q.arrayCreate != nil {
		return "cgwindow", damage
	}
	return "none", "none"
}

func (q *quartzAPI) captureSCKWindow(ctx context.Context, windowID uint32, windowBounds, visible image.Rectangle) (image.Image, error) {
	if !screenCaptureKitAvailable() {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, sckRequestTimeout)
	defer cancel()
	select {
	case sckRequestSlot <- struct{}{}:
		defer func() { <-sckRequestSlot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	runtime.LockOSThread()
	pool := objc.Send[objc.ID](objc.ID(objc.GetClass("NSAutoreleasePool")), objc.RegisterName("new"))
	defer func() {
		if pool != 0 {
			objc.Send[uintptr](pool, objc.RegisterName("drain"))
		}
		runtime.UnlockOSThread()
	}()

	filter, err := sckFilterForWindow(ctx, windowID)
	if err != nil {
		return nil, err
	}
	defer objc.Send[uintptr](filter, objc.RegisterName("release"))

	configClass := objc.ID(objc.GetClass("SCStreamConfiguration"))
	config := objc.Send[objc.ID](configClass, objc.RegisterName("new"))
	if config == 0 {
		return nil, fmt.Errorf("%w: ScreenCaptureKit configuration allocation failed", ErrUnavailable)
	}
	defer objc.Send[uintptr](config, objc.RegisterName("release"))
	if !sckConfigureScreenshot(config, windowBounds.Dx(), windowBounds.Dy()) {
		return nil, fmt.Errorf("%w: ScreenCaptureKit configuration selectors are unavailable", ErrUnavailable)
	}

	screenshot, err := q.sckScreenshot(ctx, filter, config)
	if err != nil {
		return nil, err
	}
	defer q.release(screenshot)

	full, err := q.cgImageRGBA(ctx, screenshot, windowBounds.Dx(), windowBounds.Dy())
	if err != nil {
		return nil, err
	}
	crop := image.Rect(
		visible.Min.X-windowBounds.Min.X,
		visible.Min.Y-windowBounds.Min.Y,
		visible.Max.X-windowBounds.Min.X,
		visible.Max.Y-windowBounds.Min.Y,
	)
	if crop.Empty() || !crop.In(full.Bounds()) {
		return nil, fmt.Errorf("%w: ScreenCaptureKit window crop is outside the captured frame", ErrWindowChanging)
	}
	out := image.NewRGBA(image.Rect(0, 0, crop.Dx(), crop.Dy()))
	draw.Draw(out, out.Bounds(), full, crop.Min, draw.Src)
	return out, nil
}

func (q *quartzAPI) captureSCKDisplay(ctx context.Context, displayID uint32, displayBounds image.Rectangle, outputWidth, outputHeight int) (image.Image, error) {
	if !sckDisplayCaptureAvailable() || outputWidth <= 0 || outputHeight <= 0 {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, sckRequestTimeout)
	defer cancel()
	select {
	case sckRequestSlot <- struct{}{}:
		defer func() { <-sckRequestSlot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	runtime.LockOSThread()
	pool := objc.Send[objc.ID](objc.ID(objc.GetClass("NSAutoreleasePool")), objc.RegisterName("new"))
	defer func() {
		if pool != 0 {
			objc.Send[uintptr](pool, objc.RegisterName("drain"))
		}
		runtime.UnlockOSThread()
	}()

	filter, err := sckFilterForDisplay(ctx, displayID)
	if err != nil {
		return nil, err
	}
	defer objc.Send[uintptr](filter, objc.RegisterName("release"))

	configClass := objc.ID(objc.GetClass("SCStreamConfiguration"))
	config := objc.Send[objc.ID](configClass, objc.RegisterName("new"))
	if config == 0 {
		return nil, fmt.Errorf("%w: ScreenCaptureKit configuration allocation failed", ErrUnavailable)
	}
	defer objc.Send[uintptr](config, objc.RegisterName("release"))
	if !sckConfigureScreenshot(config, outputWidth, outputHeight) {
		return nil, fmt.Errorf("%w: ScreenCaptureKit configuration selectors are unavailable", ErrUnavailable)
	}

	screenshot, err := q.sckScreenshot(ctx, filter, config)
	if err != nil {
		return nil, err
	}
	defer q.release(screenshot)
	img, err := q.cgImageRGBA(ctx, screenshot, outputWidth, outputHeight)
	if err != nil {
		return nil, err
	}
	if displayBounds.Empty() || img.Bounds().Dx() != outputWidth || img.Bounds().Dy() != outputHeight {
		return nil, fmt.Errorf("%w: ScreenCaptureKit display frame geometry mismatch", ErrWindowChanging)
	}
	return img, nil
}

type sckContentResult struct {
	content objc.ID
	failed  bool
}

func sckShareableContent(ctx context.Context) (objc.ID, error) {
	return sckShareableContentWithDesktop(ctx, true)
}

func sckShareableContentWithDesktop(ctx context.Context, excludeDesktop bool) (objc.ID, error) {
	class := objc.ID(objc.GetClass("SCShareableContent"))
	if class == 0 {
		return 0, ErrUnavailable
	}
	result := make(chan sckContentResult, 1)
	block := objc.NewBlock(func(_ objc.Block, content objc.ID, failure objc.ID) {
		if content != 0 {
			content = objc.Send[objc.ID](content, objc.RegisterName("retain"))
		}
		result <- sckContentResult{content: content, failed: failure != 0}
	})
	objc.Send[uintptr](
		class,
		objc.RegisterName("getShareableContentExcludingDesktopWindows:onScreenWindowsOnly:completionHandler:"),
		excludeDesktop,
		true,
		block,
	)
	select {
	case got := <-result:
		block.Release()
		if got.failed || got.content == 0 {
			if got.content != 0 {
				objc.Send[uintptr](got.content, objc.RegisterName("release"))
			}
			return 0, fmt.Errorf("%w: ScreenCaptureKit shareable-content query failed", ErrUnavailable)
		}
		return got.content, nil
	case <-ctx.Done():
		// Keep the block alive until the framework completes its promised
		// callback; releasing it early would make a late callback unsafe.
		go func() {
			<-result
			block.Release()
		}()
		return 0, ctx.Err()
	}
}

func sckDisplayByID(content objc.ID, displayID uint32) (objc.ID, error) {
	displays := objc.Send[objc.ID](content, objc.RegisterName("displays"))
	if displays == 0 {
		return 0, ErrUnavailable
	}
	count := int(objc.Send[uintptr](displays, objc.RegisterName("count")))
	if count < 0 || count > 64 {
		return 0, ErrUnavailable
	}
	for i := 0; i < count; i++ {
		display := objc.Send[objc.ID](displays, objc.RegisterName("objectAtIndex:"), uintptr(i))
		if display == 0 {
			continue
		}
		if objc.Send[uint32](display, objc.RegisterName("displayID")) == displayID {
			return objc.Send[objc.ID](display, objc.RegisterName("retain")), nil
		}
	}
	return 0, fmt.Errorf("%w: ScreenCaptureKit did not expose display %d", ErrUnavailable, displayID)
}

func sckFilterForDisplay(ctx context.Context, displayID uint32) (objc.ID, error) {
	content, err := sckShareableContentWithDesktop(ctx, false)
	if err != nil {
		return 0, err
	}
	defer objc.Send[uintptr](content, objc.RegisterName("release"))
	display, err := sckDisplayByID(content, displayID)
	if err != nil {
		return 0, err
	}
	defer objc.Send[uintptr](display, objc.RegisterName("release"))
	filterClass := objc.ID(objc.GetClass("SCContentFilter"))
	filter := objc.Send[objc.ID](filterClass, objc.RegisterName("alloc"))
	if filter == 0 {
		return 0, fmt.Errorf("%w: ScreenCaptureKit display-filter allocation failed", ErrUnavailable)
	}
	arrayClass := objc.ID(objc.GetClass("NSArray"))
	empty := objc.Send[objc.ID](arrayClass, objc.RegisterName("array"))
	initialized := objc.Send[objc.ID](
		filter, objc.RegisterName("initWithDisplay:excludingWindows:"), display, empty,
	)
	if initialized == 0 {
		objc.Send[uintptr](filter, objc.RegisterName("release"))
		return 0, fmt.Errorf("%w: ScreenCaptureKit rejected display filter", ErrUnavailable)
	}
	return initialized, nil
}

func (q *quartzAPI) captureSCKDesktop(ctx context.Context, rect image.Rectangle, displays []Display, nativeSize bool) (image.Image, error) {
	if rect.Empty() {
		return nil, ErrUnavailable
	}
	canvas := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	covered := false
	for _, display := range displays {
		db := image.Rect(display.X, display.Y, display.X+display.Width, display.Y+display.Height)
		intersection := rect.Intersect(db)
		if intersection.Empty() {
			continue
		}
		id64, err := strconv.ParseUint(display.ID, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid macOS display identity", ErrUnavailable)
		}
		frame, err := q.captureSCKDisplay(ctx, uint32(id64), db, db.Dx(), db.Dy())
		if err != nil {
			return nil, err
		}
		crop := intersection.Sub(db.Min)
		if !crop.In(frame.Bounds()) {
			return nil, fmt.Errorf("%w: ScreenCaptureKit display crop is outside the frame", ErrCaptureInvalid)
		}
		dst := intersection.Sub(rect.Min)
		draw.Draw(canvas, dst, frame, crop.Min, draw.Src)
		covered = true
	}
	if !covered {
		return nil, fmt.Errorf("%w: ScreenCaptureKit found no display pixels for capture", ErrUnavailable)
	}
	w, h := CaptureSize(rect)
	if nativeSize || w == canvas.Bounds().Dx() && h == canvas.Bounds().Dy() {
		return canvas, nil
	}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	xd.CatmullRom.Scale(out, out.Bounds(), canvas, canvas.Bounds(), draw.Src, nil)
	return out, nil
}

func sckWindowByID(content objc.ID, windowID uint32) (objc.ID, error) {
	windows := objc.Send[objc.ID](content, objc.RegisterName("windows"))
	if windows == 0 {
		return 0, ErrUnavailable
	}
	count := int(objc.Send[uintptr](windows, objc.RegisterName("count")))
	if count < 0 || count > maxDarwinWindowInfo {
		return 0, ErrUnavailable
	}
	for i := 0; i < count; i++ {
		window := objc.Send[objc.ID](windows, objc.RegisterName("objectAtIndex:"), uintptr(i))
		if window == 0 {
			continue
		}
		if objc.Send[uint32](window, objc.RegisterName("windowID")) == windowID {
			return objc.Send[objc.ID](window, objc.RegisterName("retain")), nil
		}
	}
	return 0, errors.Join(ErrScopeDenied, errors.New("ScreenCaptureKit did not expose the authorized window"))
}

func sckFilterForWindow(ctx context.Context, windowID uint32) (objc.ID, error) {
	content, err := sckShareableContent(ctx)
	if err != nil {
		return 0, err
	}
	defer objc.Send[uintptr](content, objc.RegisterName("release"))
	window, err := sckWindowByID(content, windowID)
	if err != nil {
		return 0, err
	}
	defer objc.Send[uintptr](window, objc.RegisterName("release"))
	filterClass := objc.ID(objc.GetClass("SCContentFilter"))
	filter := objc.Send[objc.ID](filterClass, objc.RegisterName("alloc"))
	if filter == 0 {
		return 0, fmt.Errorf("%w: ScreenCaptureKit content filter allocation failed", ErrUnavailable)
	}
	initialized := objc.Send[objc.ID](filter, objc.RegisterName("initWithDesktopIndependentWindow:"), window)
	if initialized == 0 {
		objc.Send[uintptr](filter, objc.RegisterName("release"))
		return 0, fmt.Errorf("%w: ScreenCaptureKit rejected the target window filter", ErrUnavailable)
	}
	return initialized, nil
}

func sckConfigureScreenshot(config objc.ID, width, height int) bool {
	if config == 0 || width <= 0 || height <= 0 {
		return false
	}
	required := []string{"setWidth:", "setHeight:", "setShowsCursor:"}
	for _, name := range required {
		if !objc.Send[bool](config, objc.RegisterName("respondsToSelector:"), objc.RegisterName(name)) {
			return false
		}
	}
	objc.Send[uintptr](config, objc.RegisterName("setWidth:"), uintptr(width))
	objc.Send[uintptr](config, objc.RegisterName("setHeight:"), uintptr(height))
	objc.Send[uintptr](config, objc.RegisterName("setShowsCursor:"), false)
	if objc.Send[bool](config, objc.RegisterName("respondsToSelector:"), objc.RegisterName("setScalesToFit:")) {
		objc.Send[uintptr](config, objc.RegisterName("setScalesToFit:"), true)
	}
	if objc.Send[bool](config, objc.RegisterName("respondsToSelector:"), objc.RegisterName("setShouldBeOpaque:")) {
		objc.Send[uintptr](config, objc.RegisterName("setShouldBeOpaque:"), true)
	}
	return true
}

type sckImageResult struct {
	image  uintptr
	failed bool
}

func (q *quartzAPI) sckScreenshot(ctx context.Context, filter, config objc.ID) (uintptr, error) {
	manager := objc.ID(objc.GetClass("SCScreenshotManager"))
	if manager == 0 {
		return 0, ErrUnavailable
	}
	result := make(chan sckImageResult, 1)
	block := objc.NewBlock(func(_ objc.Block, cgImage unsafe.Pointer, failure objc.ID) {
		var retained uintptr
		if cgImage != nil {
			retained = q.retain(uintptr(cgImage))
		}
		result <- sckImageResult{image: retained, failed: failure != 0}
	})
	objc.Send[uintptr](
		manager,
		objc.RegisterName("captureImageWithFilter:configuration:completionHandler:"),
		filter,
		config,
		block,
	)
	select {
	case got := <-result:
		block.Release()
		if got.failed || got.image == 0 {
			if got.image != 0 {
				q.release(got.image)
			}
			return 0, fmt.Errorf("%w: ScreenCaptureKit screenshot failed", ErrUnavailable)
		}
		return got.image, nil
	case <-ctx.Done():
		go func() {
			got := <-result
			if got.image != 0 {
				q.release(got.image)
			}
			block.Release()
		}()
		return 0, ctx.Err()
	}
}

var _ CaptureFeatureReporter = quartzDesktop{}
