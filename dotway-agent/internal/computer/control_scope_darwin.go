package computer

import (
	"context"
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

// trustAPI asks how far the permission to control other apps reaches. It never
// shows a question of macOS.
type trustAPI struct {
	trusted     func() bool
	trustedWith func(uintptr) bool
	postAccess  func() bool
	dictionary  func(uintptr, *uintptr, *uintptr, int, uintptr, uintptr) uintptr
	release     func(uintptr)

	promptOption uintptr
	no, yes      uintptr
	keys, values uintptr
	// Constants of macOS 27.3, 0 before it.
	targetOption, allApplications uintptr
}

var loadTrust = sync.OnceValues(func() (*trustAPI, error) {
	a := &trustAPI{}
	load := func(framework string, functions map[string]any, constants, places, optional map[string]*uintptr) error {
		handle, err := purego.Dlopen("/System/Library/Frameworks/"+framework+".framework/"+framework, purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if err != nil {
			return fmt.Errorf("%w: macOS %s framework is unavailable", ErrUnavailable, framework)
		}
		for name, function := range functions {
			address, err := purego.Dlsym(handle, name)
			if err != nil {
				return fmt.Errorf("%w: macOS API %s is unavailable", ErrUnavailable, name)
			}
			purego.RegisterFunc(function, address)
		}
		for name, value := range constants {
			address, err := purego.Dlsym(handle, name)
			if err != nil {
				return fmt.Errorf("%w: macOS API %s is unavailable", ErrUnavailable, name)
			}
			*value = loadPointer(address)
		}
		for name, value := range optional {
			if address, err := purego.Dlsym(handle, name); err == nil && address != 0 {
				*value = loadPointer(address)
			}
		}
		for name, place := range places {
			address, err := purego.Dlsym(handle, name)
			if err != nil {
				return fmt.Errorf("%w: macOS API %s is unavailable", ErrUnavailable, name)
			}
			*place = address
		}
		return nil
	}
	if err := load("ApplicationServices",
		map[string]any{"AXIsProcessTrusted": &a.trusted, "AXIsProcessTrustedWithOptions": &a.trustedWith},
		map[string]*uintptr{"kAXTrustedCheckOptionPrompt": &a.promptOption}, nil,
		map[string]*uintptr{"kAXTrustedCheckOptionTargetBundleIdentifier": &a.targetOption, "kAXTrustedCheckTargetAllApplications": &a.allApplications}); err != nil {
		return nil, err
	}
	if err := load("CoreGraphics", map[string]any{"CGPreflightPostEventAccess": &a.postAccess}, nil, nil, nil); err != nil {
		return nil, err
	}
	if err := load("CoreFoundation", map[string]any{"CFDictionaryCreate": &a.dictionary, "CFRelease": &a.release},
		map[string]*uintptr{"kCFBooleanFalse": &a.no, "kCFBooleanTrue": &a.yes},
		map[string]*uintptr{"kCFTypeDictionaryKeyCallBacks": &a.keys, "kCFTypeDictionaryValueCallBacks": &a.values}, nil); err != nil {
		return nil, err
	}
	if a.promptOption == 0 || a.no == 0 || a.yes == 0 {
		return nil, ErrUnavailable
	}
	return a, nil
})

// singleApps: macOS answers for one app at a time.
func (a *trustAPI) singleApps() bool { return a.targetOption != 0 && a.allApplications != 0 }

// An AX prompt is asynchronous. Even a true return from the request
// never authorizes input. Only a new, silent check can do so.
func (a *trustAPI) check(target uintptr, prompt bool) (bool, error) {
	keys, values, count := trustOptions(a.promptOption, a.targetOption, a.no, a.yes, target, prompt)
	if count == 0 {
		return false, ErrUnavailable
	}
	options := a.dictionary(0, &keys[0], &values[0], count, a.keys, a.values)
	if options == 0 {
		return false, ErrUnavailable
	}
	defer a.release(options)
	return a.trustedWith(options), nil
}

func (a *trustAPI) trustedFor(target uintptr) bool {
	if target == 0 {
		return false
	}
	ok, err := a.check(target, false)
	return err == nil && ok
}

func (a *trustAPI) scope() ControlScope {
	var all *bool
	if !a.singleApps() && (a.targetOption != 0 || a.allApplications != 0 || PresentControlSetting() == SettingProtectionOverride) {
		// A missing symbol on a new system is not evidence of global access.
		return ControlNone
	}
	if a.singleApps() {
		answer := a.trustedFor(a.allApplications)
		all = &answer
	}
	return controlScope(a.trusted(), all, a.postAccess())
}

// PresentControlScope is the live answer of macOS for this process.
func PresentControlScope() ControlScope {
	a, err := loadTrust()
	if err != nil {
		return ControlNone
	}
	return a.scope()
}

// PresentControlSetting names the page of System Settings on this Mac.
func PresentControlSetting() ControlSetting {
	version, _ := unix.Sysctl("kern.osproductversion")
	a, err := loadTrust()
	return controlSetting(version, err == nil && a.singleApps())
}

func (quartzDesktop) InputScope() ControlScope {
	return usableControlScope(PresentControlScope(), latestProbe.Load())
}

var _ InputScopeReporter = quartzDesktop{}

// inputRoute is the way that macOS accepts for events of this process: the
// event stream of the whole system, or one app that the person chose.
type inputRoute struct {
	q   *quartzAPI
	pid int32 // 0: the whole system
}

// route decides where the next events go. The caller has checked the scope of
// Dotway; this is the scope of macOS and can only narrow it. An event for one
// app cannot reach another one, whatever comes to the front meanwhile.
func (q *quartzAPI) route() (inputRoute, error) {
	route, err := q.allowedRoute()
	if err != nil {
		return route, fmt.Errorf("%w: %w", ErrInputNotSent, err)
	}
	return route, nil
}

func (q *quartzAPI) allowedRoute() (inputRoute, error) {
	a, err := loadTrust()
	if err != nil {
		return inputRoute{}, err
	}
	switch usableControlScope(a.scope(), latestProbe.Load()) {
	case ControlAllApps:
		return inputRoute{q: q}, nil
	case ControlNone:
		return inputRoute{}, fmt.Errorf("%w: %w: macOS does not let Dotway Agent control other apps", ErrUnavailable, ErrConsentRequired)
	}
	if q.postToPID == nil {
		return inputRoute{}, fmt.Errorf("%w: this macOS version cannot send input to one app", ErrUnavailable)
	}
	pid, err := q.focusedPID()
	if err != nil {
		return inputRoute{}, err
	}
	if !q.mayControl(a, pid) {
		return inputRoute{}, ErrAppNotAllowed
	}
	return inputRoute{q: q, pid: pid}, nil
}

func (q *quartzAPI) mayControl(a *trustAPI, pid int32) bool {
	bundle, err := q.runningAppBundleID(pid)
	if err != nil {
		return false
	}
	target := q.cfString(bundle)
	if target == 0 {
		return false
	}
	defer q.release(target)
	return a.trustedFor(target)
}

// check repeats the check of the scope of Dotway. The app that the events go
// to must still be the one that was checked.
func (r inputRoute) check(ctx context.Context, p *image.Point) error {
	if err := checkInput(ctx, p); err != nil {
		return err
	}
	// Consent can change during a drag, repeated click or text sequence.
	// A route is never promoted or switched halfway through an action.
	a, err := loadTrust()
	if err != nil {
		return err
	}
	if r.pid == 0 {
		if usableControlScope(a.scope(), latestProbe.Load()) != ControlAllApps {
			return ErrAppNotAllowed
		}
		return nil
	}
	if usableControlScope(a.scope(), latestProbe.Load()) != ControlChosenApps || !r.q.mayControl(a, r.pid) {
		return ErrAppNotAllowed
	}
	if pid, err := r.q.focusedPID(); err != nil || pid != r.pid {
		return fmt.Errorf("%w: another app came to the front", ErrScopeDenied)
	}
	return nil
}

func (r inputRoute) checkInitial(ctx context.Context, p *image.Point) error {
	if err := r.check(ctx, p); err != nil {
		return fmt.Errorf("%w: %w", ErrInputNotSent, err)
	}
	return nil
}

func (r inputRoute) key(event uintptr) {
	if r.pid == 0 {
		r.q.postEvent(0, event) // kCGHIDEventTap
		return
	}
	r.q.postToPID(r.pid, event)
}

// Fields of a mouse event that name its window. macOS fills them in for events
// of the whole system, but not for those of one app.
const (
	eventWindowNumber      = 51
	eventWindowUnderPoint  = 91 // kCGMouseEventWindowUnderMousePointer
	eventWindowTakingPoint = 92 // kCGMouseEventWindowUnderMousePointerThatCanHandleThisEvent
)

// windowAt returns the window of the chosen app under a point, and fails when
// the window of another program takes the click there.
func (r inputRoute) windowAt(ctx context.Context, p image.Point) (uint32, error) {
	if r.pid == 0 {
		return 0, nil
	}
	items, err := r.q.cgWindows(ctx, cgWindowListOnScreenOnly|cgWindowListExcludeDesktopElements, false)
	if err != nil {
		return 0, err
	}
	number, ok := windowOfApp(items, r.q.windowTakingPoint(p), r.pid, p)
	if !ok {
		return 0, fmt.Errorf("%w: %w", ErrScopeDenied, errPointerElsewhere)
	}
	return number, nil
}

func (r inputRoute) mouse(event uintptr, window uint32) {
	if r.pid == 0 {
		r.q.postEvent(0, event)
		return
	}
	for _, field := range []uint32{eventWindowNumber, eventWindowUnderPoint, eventWindowTakingPoint} {
		r.q.setEventInt(event, field, int64(window))
	}
	r.q.postToPID(r.pid, event)
}

// Avoid prompt storms while the person considers Ask First. The time is
// local to this Agent and is never used as proof of permission.
var lastTargetRequest struct {
	sync.Mutex
	at time.Time
}

// RequestForegroundConsent can only ask for the actual foreground bundle.
// Do not reach for a global request from an action. AX can be unavailable
// until the user answers, so verify the foreground with the window server.
func (quartzDesktop) RequestForegroundConsent(ctx context.Context, allowed func(Window) bool) bool {
	a, err := loadTrust()
	if err != nil || !a.singleApps() || allowed == nil || a.scope() == ControlAllApps {
		return false
	}
	q, err := beginQuartz(ctx)
	if err != nil {
		return false
	}
	pid, err := q.focusedPID()
	if err != nil {
		return false
	}
	items, err := q.cgWindows(ctx, cgWindowListOnScreenOnly|cgWindowListExcludeDesktopElements, false)
	if err != nil {
		return false
	}
	for _, item := range items {
		if item.layer != 0 || item.bounds.Empty() {
			continue
		}
		if item.pid != pid {
			return false
		}
		w, err := q.windowFromCG(item)
		if err != nil || !w.Controllable || !allowed(w) {
			return false
		}
		bundle, err := q.runningAppBundleID(pid)
		if err != nil || DarwinAppScopeID(bundle) != w.ScopeID {
			return false
		}
		target := q.cfString(bundle)
		if target == 0 {
			return false
		}
		defer q.release(target)
		if a.trustedFor(target) {
			return false
		}
		if now, err := q.focusedPID(); err != nil || now != pid || ctx.Err() != nil || !allowed(w) {
			return false
		}
		lastTargetRequest.Lock()
		if time.Since(lastTargetRequest.at) < time.Minute {
			lastTargetRequest.Unlock()
			return false
		}
		lastTargetRequest.at = time.Now()
		lastTargetRequest.Unlock()
		_, err = a.check(target, true)
		return err == nil
	}
	return false
}
