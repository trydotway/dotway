package computer

import (
	"slices"
	"strings"
)

// These are the child windows that the GPU process of a browser attaches to a
// browser window to present that window's own content. The class only selects
// candidates. It is public, so it is never evidence of origin.
const (
	chromiumRendererClass = "Intermediate D3D Window"
	firefoxRendererClass  = "MozillaCompositorWindowClass"
)

var rendererClasses = []string{chromiumRendererClass, firefoxRendererClass}

// rendererOrigin is native evidence about the process behind a child surface.
// The zero value denies: a query that fails leaves its field empty.
type rendererOrigin struct {
	ownerStarted int64 // creation time of the process that owns the captured window
	started      int64 // creation time of the renderer process
	spawnerPID   int   // process that created the renderer process
	sameUser     bool  // same user SID and interactive session
	attached     bool  // direct child of exactly the captured top-level window
	capturable   bool  // the captured window has no capture protection
}

// spawnedBy proves that owner itself created the renderer process. A PID alone
// is not proof because Windows reuses it: if the real creator had exited, the
// process that now holds its PID would be younger than the renderer.
func (o rendererOrigin) spawnedBy(owner Window) bool {
	return owner.PID > 0 && o.spawnerPID == owner.PID && o.ownerStarted > 0 && o.ownerStarted < o.started
}

// independentlyApprovedRenderer decides whether a surface drawn by another
// process is really the content of the captured window. A renderer never
// inherits a grant: the live grant must allow both windows, and the operating
// system must show that the window's own process created this renderer from the
// same executable, for the same user, directly inside this window. Executable
// names give no approval. Every other cross-process child stays opaque black.
//
// The renderer may have fewer rights than the window, never more: Chromium and
// Firefox take the administrator's rights away from their GPU process, so an
// elevated browser never has an elevated renderer.
func independentlyApprovedRenderer(parent, child Window, class string, origin rendererOrigin, allow func(Window) bool) bool {
	if allow == nil || !slices.Contains(rendererClasses, class) ||
		!parent.Controllable || !child.Controllable || child.Elevated && !parent.Elevated ||
		child.PID <= 0 || parent.PID == child.PID ||
		parent.ScopeID == "" || child.ScopeID != parent.ScopeID ||
		parent.WindowID == "" || child.WindowID == "" ||
		!strings.EqualFold(parent.ProcessName, child.ProcessName) {
		return false
	}
	if !origin.spawnedBy(parent) || !origin.sameUser || !origin.attached || !origin.capturable {
		return false
	}
	return allow(parent) && allow(child)
}
