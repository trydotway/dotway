package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

type quartzDesktop struct{}

func New() Backend { return quartzDesktop{} }

type cgPoint struct{ X, Y float64 }
type cgSize struct{ Width, Height float64 }
type cgRect struct {
	Origin cgPoint
	Size   cgSize
}

type quartzAPI struct {
	consoleUser         func(uintptr, *uint32, *uint32) uintptr
	retain              func(uintptr) uintptr
	release             func(uintptr)
	cfHash              func(uintptr) uintptr
	cfEqual             func(uintptr, uintptr) bool
	cfTypeID            func(uintptr) uintptr
	stringTypeID        func() uintptr
	numberTypeID        func() uintptr
	arrayCount          func(uintptr) int
	arrayValue          func(uintptr, int) uintptr
	arrayCreate         func(uintptr, *uintptr, int, uintptr) uintptr
	dictValue           func(uintptr, uintptr) uintptr
	numberValue         func(uintptr, int, unsafe.Pointer) bool
	makeString          func(uintptr, *byte, int, uint32, bool) uintptr
	stringLength        func(uintptr) int
	getString           func(uintptr, *byte, int, uint32) bool
	screenAccess        func() bool
	postAccess          func() bool
	axTrusted           func() bool
	activeDisplays      func(uint32, *uint32, *uint32) int32
	mainDisplay         func() uint32
	displayBounds       func(uint32) cgRect
	captureWindow       func(cgRect, uint32, uint32, uint32) uintptr
	captureWindows      func(cgRect, uintptr, uint32) uintptr
	windowInfo          func(uint32, uint32) uintptr
	rectFromDict        func(uintptr, *cgRect) bool
	makeColorSpace      func() uintptr
	makeNamedColorSpace func(uintptr) uintptr
	makeBitmap          func(*byte, uintptr, uintptr, uintptr, uintptr, uintptr, uint32) uintptr
	drawImage           func(uintptr, cgRect, uintptr)
	makeMouseEvent      func(uintptr, uint32, cgPoint, uint32) uintptr
	makeScrollEvent     func(uintptr, uint32, uint32, int32, int32, int32) uintptr
	setEventLocation    func(uintptr, cgPoint)
	makeKeyEvent        func(uintptr, uint16, bool) uintptr
	setUnicode          func(uintptr, uintptr, *uint16)
	setEventInt         func(uintptr, uint32, int64)
	getEventInt         func(uintptr, uint32) int64
	setFlags            func(uintptr, uint64)
	postEvent           func(uint32, uintptr)
	postToPID           func(int32, uintptr)
	makeAXSystem        func() uintptr
	makeAXApp           func(int32) uintptr
	axPID               func(uintptr, *int32) int32
	frontProcess        func(*uint64) int16 // the serial number is two 32-bit words
	processPID          func(*uint64, *int32) int32
	axAttribute         func(uintptr, uintptr, *uintptr) int32
	axAttributeCount    func(uintptr, uintptr, *int) int32
	axAttributeSlice    func(uintptr, uintptr, int, int, *uintptr) int32
	axPerformAction     func(uintptr, uintptr) int32
	getAXValue          func(uintptr, uint32, unsafe.Pointer) bool
	procPIDPath         func(int32, *byte, uint32) int32
}

var loadQuartz = sync.OnceValues(func() (*quartzAPI, error) {
	q := &quartzAPI{}
	for _, library := range []struct {
		name     string
		bindings map[string]any
	}{
		{"SystemConfiguration", map[string]any{"SCDynamicStoreCopyConsoleUser": &q.consoleUser}},
		{"CoreFoundation", map[string]any{
			"CFRetain": &q.retain, "CFRelease": &q.release, "CFHash": &q.cfHash, "CFEqual": &q.cfEqual, "CFGetTypeID": &q.cfTypeID,
			"CFStringGetTypeID": &q.stringTypeID, "CFNumberGetTypeID": &q.numberTypeID,
			"CFArrayGetCount": &q.arrayCount, "CFArrayGetValueAtIndex": &q.arrayValue, "CFArrayCreate": &q.arrayCreate,
			"CFDictionaryGetValue": &q.dictValue, "CFNumberGetValue": &q.numberValue,
			"CFStringCreateWithBytes": &q.makeString, "CFStringGetLength": &q.stringLength, "CFStringGetCString": &q.getString,
		}},
		{"CoreGraphics", map[string]any{
			"CGPreflightScreenCaptureAccess": &q.screenAccess, "CGPreflightPostEventAccess": &q.postAccess,
			"CGGetActiveDisplayList": &q.activeDisplays, "CGMainDisplayID": &q.mainDisplay, "CGDisplayBounds": &q.displayBounds,
			"CGWindowListCopyWindowInfo": &q.windowInfo, "CGRectMakeWithDictionaryRepresentation": &q.rectFromDict,
			"CGColorSpaceCreateDeviceRGB": &q.makeColorSpace, "CGColorSpaceCreateWithName": &q.makeNamedColorSpace,
			"CGBitmapContextCreate": &q.makeBitmap,
			"CGContextDrawImage":    &q.drawImage, "CGEventCreateMouseEvent": &q.makeMouseEvent, "CGEventCreateKeyboardEvent": &q.makeKeyEvent,
			"CGEventKeyboardSetUnicodeString": &q.setUnicode, "CGEventSetIntegerValueField": &q.setEventInt, "CGEventGetIntegerValueField": &q.getEventInt, "CGEventSetFlags": &q.setFlags, "CGEventPost": &q.postEvent, "CGEventPostToPid": &q.postToPID,
		}},
		{"ApplicationServices", map[string]any{
			"AXIsProcessTrusted": &q.axTrusted, "AXUIElementCreateSystemWide": &q.makeAXSystem, "AXUIElementCreateApplication": &q.makeAXApp,
			"AXUIElementGetPid": &q.axPID, "AXUIElementCopyAttributeValue": &q.axAttribute,
			"AXUIElementGetAttributeValueCount": &q.axAttributeCount, "AXUIElementCopyAttributeValues": &q.axAttributeSlice,
			"AXUIElementPerformAction": &q.axPerformAction, "AXValueGetValue": &q.getAXValue,
		}},
		{"AppKit", nil},
	} {
		path := "/System/Library/Frameworks/" + library.name + ".framework/" + library.name
		handle, err := purego.Dlopen(path, purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if err != nil {
			return nil, fmt.Errorf("%w: macOS %s framework is unavailable", ErrUnavailable, library.name)
		}
		for name, binding := range library.bindings {
			symbol, err := purego.Dlsym(handle, name)
			if err != nil {
				return nil, fmt.Errorf("%w: macOS API %s is unavailable", ErrUnavailable, name)
			}
			purego.RegisterFunc(binding, symbol)
		}
		if library.name == "ApplicationServices" {
			// Old calls that a later macOS may drop, see frontPID.
			for name, binding := range map[string]any{"GetFrontProcess": &q.frontProcess, "GetProcessPID": &q.processPID} {
				if symbol, err := purego.Dlsym(handle, name); err == nil {
					purego.RegisterFunc(binding, symbol)
				}
			}
		}
		if library.name == "CoreGraphics" {
			if symbol, err := purego.Dlsym(handle, "CGWindowListCreateImage"); err == nil {
				purego.RegisterFunc(&q.captureWindow, symbol)
			}
			if symbol, err := purego.Dlsym(handle, "CGWindowListCreateImageFromArray"); err == nil {
				purego.RegisterFunc(&q.captureWindows, symbol)
			}
			if symbol, err := purego.Dlsym(handle, "CGEventCreateScrollWheelEvent2"); err == nil {
				purego.RegisterFunc(&q.makeScrollEvent, symbol)
			}
			if symbol, err := purego.Dlsym(handle, "CGEventSetLocation"); err == nil {
				purego.RegisterFunc(&q.setEventLocation, symbol)
			}
		}
	}
	libproc, err := purego.Dlopen("/usr/lib/libproc.dylib", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("%w: macOS libproc is unavailable", ErrUnavailable)
	}
	procPath, err := purego.Dlsym(libproc, "proc_pidpath")
	if err != nil {
		return nil, fmt.Errorf("%w: macOS proc_pidpath is unavailable", ErrUnavailable)
	}
	purego.RegisterFunc(&q.procPIDPath, procPath)
	return q, nil
})

func beginQuartz(ctx context.Context) (*quartzAPI, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q, err := loadQuartz()
	if err != nil {
		return nil, err
	}
	var uid, gid uint32
	user := q.consoleUser(0, &uid, &gid)
	if user == 0 {
		return nil, fmt.Errorf("%w: macOS has no active console user", ErrUnavailable)
	}
	q.release(user)
	if uid == 0 || int(uid) != os.Geteuid() {
		return nil, fmt.Errorf("%w: the Agent must run as the active macOS console user", ErrUnavailable)
	}
	return q, nil
}

func (q *quartzAPI) checkScreenCapturePermission() error {
	if recent := latestProbe.Load(); !q.screenAccess() || recent != nil && !recent.ScreenRecording {
		return fmt.Errorf("%w: %w: macOS Screen Recording permission is required", ErrUnavailable, ErrConsentRequired)
	}
	return nil
}

func (q *quartzAPI) makeSRGBColorSpace() uintptr {
	if q.makeNamedColorSpace != nil {
		name := q.cfString("kCGColorSpaceSRGB")
		if name != 0 {
			defer q.release(name)
			if space := q.makeNamedColorSpace(name); space != 0 {
				return space
			}
		}
	}
	return q.makeColorSpace()
}

func (q *quartzAPI) checkCapture() error {
	if err := q.checkScreenCapturePermission(); err != nil {
		return err
	}
	if screenCaptureKitAvailable() {
		return nil
	}
	if q.captureWindow == nil && !(sckDisplayCaptureEnabled() && sckDisplayCaptureAvailable()) {
		return fmt.Errorf("%w: this macOS version requires a ScreenCaptureKit adapter", ErrUnavailable)
	}
	return nil
}

func (quartzDesktop) CheckCaptureSession(ctx context.Context) error {
	q, err := beginQuartz(ctx)
	if err != nil {
		return err
	}
	if err := q.checkScreenCapturePermission(); err != nil {
		return err
	}
	if (sckDisplayCaptureEnabled() && sckDisplayCaptureAvailable()) ||
		(sckWindowCaptureEnabled() && screenCaptureKitAvailable()) {
		return nil
	}
	if q.captureWindow == nil || q.captureWindows == nil || q.arrayCreate == nil {
		return fmt.Errorf("%w: this macOS version requires a ScreenCaptureKit scoped adapter", ErrUnavailable)
	}
	return nil
}

func (r cgRect) image() image.Rectangle {
	return image.Rect(int(math.Floor(r.Origin.X)), int(math.Floor(r.Origin.Y)),
		int(math.Ceil(r.Origin.X+r.Size.Width)), int(math.Ceil(r.Origin.Y+r.Size.Height)))
}

func (q *quartzAPI) displays() ([]Display, image.Rectangle, error) {
	var ids [64]uint32
	var count uint32
	if code := q.activeDisplays(uint32(len(ids)), &ids[0], &count); code != 0 || count == 0 || count > uint32(len(ids)) {
		return nil, image.Rectangle{}, errors.New("could not enumerate active macOS displays")
	}
	main := q.mainDisplay()
	var overall image.Rectangle
	displays := make([]Display, 0, count)
	for _, id := range ids[:count] {
		bounds := q.displayBounds(id).image()
		overall = overall.Union(bounds)
		displays = append(displays, Display{ID: strconv.FormatUint(uint64(id), 10), Primary: id == main, Bounds: BoundsOf(bounds)})
	}
	return displays, overall, nil
}

func (quartzDesktop) Displays(ctx context.Context) ([]Display, error) {
	q, err := beginQuartz(ctx)
	if err != nil {
		return nil, err
	}
	items, _, err := q.displays()
	return items, err
}

func (quartzDesktop) Capture(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	return (quartzDesktop{}).capture(ctx, region, false)
}

func (quartzDesktop) CaptureNative(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	return (quartzDesktop{}).capture(ctx, region, true)
}

func (quartzDesktop) capture(ctx context.Context, region *image.Rectangle, nativeSize bool) (image.Image, error) {
	q, err := beginQuartz(ctx)
	if err != nil {
		return nil, err
	}
	if err := q.checkCapture(); err != nil {
		return nil, err
	}
	displays, desktop, err := q.displays()
	if err != nil {
		return nil, err
	}
	rect := desktop
	if region != nil {
		rect = *region
	}
	if rect.Empty() || !rect.In(desktop) || int64(rect.Dx())*int64(rect.Dy()) > MaxCapturePixels {
		return nil, errors.New("capture region is outside supported desktop bounds")
	}
	w, h := rect.Dx(), rect.Dy()
	if !nativeSize {
		w, h = CaptureSize(rect)
	}

	// ScreenCaptureKit display routing is intentionally qualification-gated.
	// It is selected only for an exact single-display request; aggregate or
	// partial-region requests remain on the prior same-scope path until native
	// Retina/multi-display evidence proves equivalent geometry.
	if sckDisplayCaptureEnabled() && sckDisplayCaptureAvailable() {
		for _, display := range displays {
			displayRect := image.Rect(display.X, display.Y, display.X+display.Width, display.Y+display.Height)
			if rect != displayRect {
				continue
			}
			displayID, parseErr := strconv.ParseUint(display.ID, 10, 32)
			if parseErr != nil {
				return nil, fmt.Errorf("%w: invalid macOS display identity", ErrUnavailable)
			}
			return q.captureSCKDisplay(ctx, uint32(displayID), displayRect, w, h)
		}
	}

	if screenCaptureKitAvailable() {
		if frame, sckErr := q.captureSCKDesktop(ctx, rect, displays, nativeSize); sckErr == nil {
			return frame, nil
		} else if err := ctx.Err(); err != nil {
			return nil, err
		} else if q.captureWindow == nil {
			return nil, sckErr
		}
	}
	if q.captureWindow == nil {
		return nil, fmt.Errorf("%w: no qualified macOS display capture API is available", ErrUnavailable)
	}
	request := cgRect{cgPoint{float64(rect.Min.X), float64(rect.Min.Y)}, cgSize{float64(rect.Dx()), float64(rect.Dy())}}
	screenshot := q.captureWindow(request, 1, 0, 1<<4) // OnScreenOnly, nominal resolution.
	if screenshot == 0 {
		return nil, fmt.Errorf("%w: macOS returned no screenshot", ErrUnavailable)
	}
	defer q.release(screenshot)
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	rgb := q.makeSRGBColorSpace()
	if rgb == 0 {
		return nil, errors.New("could not create macOS capture color space")
	}
	defer q.release(rgb)

	var pin runtime.Pinner
	pin.Pin(&out.Pix[0])
	defer pin.Unpin()
	native := q.makeBitmap(&out.Pix[0], uintptr(w), uintptr(h), 8, uintptr(out.Stride), rgb, 4<<12|1)
	if native == 0 {
		return nil, errors.New("could not create macOS capture bitmap")
	}
	defer q.release(native)
	q.drawImage(native, cgRect{Size: cgSize{float64(w), float64(h)}}, screenshot)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

const utf8Encoding = 0x08000100

func (q *quartzAPI) cfString(value string) uintptr {
	data := []byte(value)
	if len(data) == 0 {
		data = []byte{0}
	}
	return q.makeString(0, &data[0], len(value), utf8Encoding, false)
}

func (q *quartzAPI) copyString(ref uintptr, limit int) (string, error) {
	if ref == 0 {
		return "", nil
	}
	if q.stringLength(ref) > limit {
		return "", errors.New("macOS text exceeds the supported limit")
	}
	buffer := make([]byte, limit+1)
	if !q.getString(ref, &buffer[0], len(buffer), utf8Encoding) {
		return "", errors.New("could not read bounded UTF-8 text from macOS")
	}
	for i, b := range buffer {
		if b == 0 {
			return string(buffer[:i]), nil
		}
	}
	return "", errors.New("macOS text has no terminator")
}

func (q *quartzAPI) attribute(object uintptr, kind string) uintptr {
	value, _ := q.readAttribute(object, kind)
	return value
}

// readAttribute also returns the error code of macOS, 0 for success.
func (q *quartzAPI) readAttribute(object uintptr, kind string) (uintptr, int32) {
	key := q.cfString(kind)
	if key == 0 {
		return 0, 0
	}
	defer q.release(key)
	var value uintptr
	if code := q.axAttribute(object, key, &value); code != 0 {
		return 0, code
	}
	return value, 0
}

func (q *quartzAPI) processPath(pid int32) string {
	if pid <= 0 || q.procPIDPath == nil {
		return ""
	}
	var buf [4096]byte
	n := q.procPIDPath(pid, &buf[0], uint32(len(buf)))
	if n <= 0 || int(n) > len(buf) {
		return ""
	}
	path := strings.TrimRight(string(buf[:n]), "\x00")
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}

func (q *quartzAPI) runningAppBundleID(pid int32) (string, error) {
	if pid <= 0 {
		return "", ErrAppUnverifiable
	}
	runtime.LockOSThread()
	pool := objc.Send[objc.ID](objc.ID(objc.GetClass("NSAutoreleasePool")), objc.RegisterName("new"))
	defer func() {
		if pool != 0 {
			objc.Send[uintptr](pool, objc.RegisterName("drain"))
		}
		runtime.UnlockOSThread()
	}()
	class := objc.ID(objc.GetClass("NSRunningApplication"))
	if class == 0 {
		return "", fmt.Errorf("%w: NSRunningApplication is unavailable", ErrUnavailable)
	}
	app := objc.Send[objc.ID](class, objc.RegisterName("runningApplicationWithProcessIdentifier:"), pid)
	if app == 0 {
		return "", ErrAppUnverifiable
	}
	bundle := objc.Send[objc.ID](app, objc.RegisterName("bundleIdentifier"))
	if bundle == 0 {
		return "", ErrAppUnverifiable
	}
	id, err := q.copyString(uintptr(bundle), 255)
	if err != nil || !bundleIDPattern.MatchString(id) {
		return "", ErrAppUnverifiable
	}
	return id, nil
}

func protectedDarwinProcess(path string) bool {
	name := strings.ToLower(filepath.Base(path))
	switch name {
	case "dotway", "dotway-agent", "dotway-desktop", "loginwindow", "securityagent", "authorizationhost", "system settings", "system preferences", "usernotificationcenter", "coreauthui", "securityuiagent", "universalaccessauthwarn", "systemuiserver", "dock", "finder", "controlcenter", "notificationcenter":
		return true
	default:
		return passwordManager(name)
	}
}

func (quartzDesktop) ActiveWindow(ctx context.Context) (Window, error) {
	q, err := beginQuartz(ctx)
	if err != nil {
		return Window{}, err
	}
	if !q.axTrusted() {
		return Window{}, ErrAppNotAllowed
	}
	pid, err := q.focusedPID()
	if err != nil {
		return Window{}, err
	}
	path := q.processPath(pid)
	if path == "" {
		return Window{}, errors.New("could not identify active macOS application executable")
	}
	app := q.makeAXApp(pid)
	if app == 0 {
		return Window{}, fmt.Errorf("%w: the active macOS application has no accessibility object", ErrUnavailable)
	}
	defer q.release(app)
	window, code := q.readAttribute(app, "AXFocusedWindow")
	if window == 0 && code == axAppNotAllowed {
		return Window{}, ErrAppNotAllowed
	}
	if window == 0 {
		return Window{}, fmt.Errorf("no active desktop window (accessibility answer %d)", code)
	}
	defer q.release(window)
	active, err := q.describeDarwinAXWindow(ctx, window, pid, path)
	if err != nil {
		return Window{}, err
	}
	// Two questions were asked. The answers belong together only while the
	// same app keeps the keyboard.
	if now, err := q.focusedPID(); err != nil || now != pid {
		return Window{}, ErrWindowChanging
	}
	return active, nil
}

// focusedPID names the app that has the keyboard. The system-wide element
// knows it, also when a panel such as Spotlight took the keyboard from the app
// in front. But on macOS 14 it was seen without an answer for some apps. Then
// the app in front, as the window server knows it, is the one, and such a panel
// is not noticed.
func (q *quartzAPI) focusedPID() (int32, error) {
	if system := q.makeAXSystem(); system != 0 {
		app, _ := q.readAttribute(system, "AXFocusedApplication")
		q.release(system)
		if app != 0 {
			var pid int32
			code := q.axPID(app, &pid)
			q.release(app)
			if code == 0 && pid > 0 {
				return pid, nil
			}
		}
	}
	return q.frontPID()
}

// frontPID needs no permission. NSWorkspace would know the same, but follows
// changes only in a program with a main run loop, which the Agent has not.
func (q *quartzAPI) frontPID() (int32, error) {
	if q.frontProcess == nil || q.processPID == nil {
		return 0, fmt.Errorf("%w: this macOS version does not name the application in front", ErrUnavailable)
	}
	var serial uint64
	var pid int32
	if q.frontProcess(&serial) != 0 || q.processPID(&serial, &pid) != 0 || pid <= 0 {
		return 0, errors.New("no active macOS application")
	}
	return pid, nil
}

func (d quartzDesktop) Click(ctx context.Context, p image.Point, button string, double bool) error {
	count := 1
	if double {
		count = 2
	}
	return d.ClickWithOptions(ctx, p, button, count, 0)
}

func (quartzDesktop) ClickWithOptions(ctx context.Context, p image.Point, button string, count int, mods Modifier) error {
	if count < 1 || count > 3 {
		return errors.New("click count must be between 1 and 3")
	}
	q, err := beginQuartz(ctx)
	if err != nil {
		return err
	}
	route, err := q.route()
	if err != nil {
		return err
	}
	displays, _, err := q.displays()
	if err != nil {
		return err
	}
	onDisplay := false
	for _, display := range displays {
		b := display.Bounds
		if p.In(image.Rect(b.X, b.Y, b.X+b.Width, b.Y+b.Height)) {
			onDisplay = true
			break
		}
	}
	if !onDisplay {
		return errors.New("mouse coordinates are outside desktop bounds")
	}
	point := cgPoint{float64(p.X), float64(p.Y)}
	var down, up, btn uint32
	switch button {
	case "left":
		down, up = 1, 2
	case "right":
		down, up, btn = 3, 4, 1
	default:
		return errors.New("unsupported mouse button")
	}
	if mods != 0 {
		if err := route.checkInitial(ctx, &p); err != nil {
			return fmt.Errorf("%w: %w", ErrInputNotSent, err)
		}
		if err := q.postKeys(modifierSteps(mods, true), route.key); err != nil {
			return err
		}
		defer func() { _ = q.postKeys(modifierSteps(mods, false), route.key) }()
	}
	delay := 90 * time.Millisecond
	if count > 1 {
		eventClass := objc.ID(objc.GetClass("NSEvent"))
		if eventClass != 0 {
			seconds := objc.Send[float64](eventClass, objc.RegisterName("doubleClickInterval"))
			if seconds >= .05 && seconds <= 5 {
				delay = time.Duration(seconds*float64(time.Second)) / 4
			}
		}
	}
	for click := 1; click <= count; click++ {
		if err := route.check(ctx, &p); err != nil {
			if click == 1 {
				return fmt.Errorf("%w: %w", ErrInputNotSent, err)
			}
			return err
		}
		window, err := route.windowAt(ctx, p)
		if err != nil && click == 1 {
			return fmt.Errorf("%w: %w", ErrInputNotSent, err)
		}
		if err != nil {
			return err
		}
		if route.pid != 0 && click == 1 {
			// The system moves the pointer for its own events. One app alone
			// has to hear first that it is there.
			move := q.makeMouseEvent(0, 5, point, 0)
			if move == 0 {
				return errors.New("could not create macOS move event")
			}
			q.setFlags(move, darwinFlags(mods))
			route.mouse(move, window)
			q.release(move)
			if err := wait(ctx, 15*time.Millisecond); err != nil {
				return err
			}
			// Hover can open a menu or a different window.
			if err := route.check(ctx, &p); err != nil {
				return err
			}
			if now, err := route.windowAt(ctx, p); err != nil || now != window {
				return ErrWindowChanging
			}
		}
		d, u := q.makeMouseEvent(0, down, point, btn), q.makeMouseEvent(0, up, point, btn)
		if d != 0 && u != 0 {
			// Said also when there are none: an event starts with what macOS
			// takes for held.
			flags := darwinFlags(mods)
			q.setFlags(d, flags)
			q.setFlags(u, flags)
		}
		if err := q.postPair(d, u, int64(click), func(event uintptr) { route.mouse(event, window) }); err != nil {
			return err
		}
		if click < count {
			if err := wait(ctx, delay); err != nil {
				return err
			}
		}
	}
	return nil
}

func (q *quartzAPI) postPair(down, up uintptr, clickCount int64, post func(uintptr)) error {
	if down != 0 {
		defer q.release(down)
	}
	if up != 0 {
		defer q.release(up)
	}
	if down == 0 || up == 0 {
		return errors.New("could not create macOS input event")
	}
	if clickCount != 0 {
		q.setEventInt(down, 1, clickCount) // kCGMouseEventClickState.
		q.setEventInt(up, 1, clickCount)
	}
	post(down)
	post(up)
	return nil
}

func (quartzDesktop) Type(ctx context.Context, text string, delay time.Duration) error {
	q, err := beginQuartz(ctx)
	if err != nil {
		return err
	}
	route, err := q.route()
	if err != nil {
		return err
	}
	if err := route.checkInitial(ctx, nil); err != nil {
		return err
	}
	typed := 0
	for _, r := range text {
		if err := ctx.Err(); err != nil {
			return err
		}
		// The window can change while a long text is typed.
		if typed++; typed%16 == 0 {
			if err := route.check(ctx, nil); err != nil {
				return err
			}
		}
		units := utf16.AppendRune(nil, r)
		down, up := q.makeKeyEvent(0, 0, true), q.makeKeyEvent(0, 0, false)
		if down != 0 && up != 0 {
			q.setUnicode(down, uintptr(len(units)), &units[0])
			q.setUnicode(up, uintptr(len(units)), &units[0])
			q.setFlags(down, 0)
			q.setFlags(up, 0)
		}
		if err := q.postPair(down, up, 0, route.key); err != nil {
			return err
		}
		if err := wait(ctx, delay); err != nil {
			return err
		}
	}
	return nil
}

func pasteboard() (objc.ID, func(), error) {
	runtime.LockOSThread()
	pool := objc.Send[objc.ID](objc.ID(objc.GetClass("NSAutoreleasePool")), objc.RegisterName("new"))
	close := func() {
		objc.Send[uintptr](pool, objc.RegisterName("drain"))
		runtime.UnlockOSThread()
	}
	value := objc.Send[objc.ID](objc.ID(objc.GetClass("NSPasteboard")), objc.RegisterName("generalPasteboard"))
	if value == 0 {
		close()
		return 0, nil, fmt.Errorf("%w: the macOS pasteboard is unavailable", ErrUnavailable)
	}
	return value, close, nil
}

func (quartzDesktop) ReadClipboard(ctx context.Context) (string, error) {
	q, err := beginQuartz(ctx)
	if err != nil {
		return "", err
	}
	board, end, err := pasteboard()
	if err != nil {
		return "", err
	}
	defer end()
	kind := q.cfString("public.utf8-plain-text")
	if kind == 0 {
		return "", errors.New("could not create macOS pasteboard type")
	}
	defer q.release(kind)
	value := objc.Send[objc.ID](board, objc.RegisterName("stringForType:"), objc.ID(kind))
	return q.copyString(uintptr(value), MaxClipboardBytes)
}

func (quartzDesktop) WriteClipboard(ctx context.Context, text string) error {
	if len(text) > MaxClipboardBytes || !utf8.ValidString(text) {
		return errors.New("invalid or oversized clipboard text")
	}
	q, err := beginQuartz(ctx)
	if err != nil {
		return err
	}
	board, end, err := pasteboard()
	if err != nil {
		return err
	}
	defer end()
	kind, value := q.cfString("public.utf8-plain-text"), q.cfString(text)
	if kind != 0 {
		defer q.release(kind)
	}
	if value != 0 {
		defer q.release(value)
	}
	if kind == 0 || value == 0 {
		return errors.New("could not prepare macOS pasteboard text")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	objc.Send[int](board, objc.RegisterName("clearContents"))
	if !objc.Send[bool](board, objc.RegisterName("setString:forType:"), objc.ID(value), objc.ID(kind)) {
		return errors.New("could not write text to macOS pasteboard")
	}
	return nil
}
