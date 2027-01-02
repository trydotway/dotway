package computer

import (
	"image"
	"runtime"
	"sync"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// loadHitTest connects this process to the window server the way AppKit needs
// it. Without that, AppKit knows no window of another program.
var loadHitTest = sync.OnceValue(func() bool {
	handle, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return false
	}
	symbol, err := purego.Dlsym(handle, "NSApplicationLoad")
	if err != nil {
		return false
	}
	var load func() bool
	purego.RegisterFunc(&load, symbol)
	return load() && objc.Send[bool](objc.ID(objc.GetClass("NSWindow")), objc.RegisterName("respondsToSelector:"), objc.RegisterName("windowNumberAtPoint:belowWindowWithWindowNumber:"))
})

// windowTakingPoint asks the window server which window gets a click at p, 0
// when it does not say. The place in the window list cannot tell: the Dock and
// Notification Center keep clear windows as large as the screen above all
// others, and a click passes through their clear parts.
func (q *quartzAPI) windowTakingPoint(p image.Point) uint32 {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.Send[objc.ID](objc.ID(objc.GetClass("NSAutoreleasePool")), objc.RegisterName("new"))
	if pool != 0 {
		defer objc.Send[uintptr](pool, objc.RegisterName("drain"))
	}
	if !loadHitTest() {
		return 0
	}
	// AppKit counts from the bottom of the main display.
	main := q.displayBounds(q.mainDisplay())
	at := cgPoint{X: float64(p.X) + .5, Y: main.Size.Height - float64(p.Y) - .5}
	number := objc.Send[int](objc.ID(objc.GetClass("NSWindow")), objc.RegisterName("windowNumberAtPoint:belowWindowWithWindowNumber:"), at, 0)
	if number <= 0 || int64(number) > int64(^uint32(0)) {
		return 0
	}
	return uint32(number)
}
