package computer

import (
	"context"
	"errors"
	"image"
	"strconv"
	"strings"
	"sync"
)

type captureWindowKey struct{}

// WithCaptureWindow binds a window observation to its corroborated native
// surface. The numeric id stays in this process. Device grants still apply.
func WithCaptureWindow(ctx context.Context, w Window) context.Context {
	if w.cgNumber == 0 {
		return ctx
	}
	return context.WithValue(ctx, captureWindowKey{}, w)
}

// SameInputSurface rejects sibling windows in a single Mac process even
// when the device allows the entire application.
func SameInputSurface(active, hit Window) bool {
	return active.cgNumber == 0 || active.cgNumber == hit.cgNumber && active.PID == hit.PID && active.ScopeID == hit.ScopeID
}

func captureSurface(list []darwinCGWindow, w Window) (darwinCGWindow, error) {
	if w.PID <= 0 || w.cgNumber == 0 || !w.Controllable || w.ScopeID == "" || w.RootOwnerID == "" {
		return darwinCGWindow{}, ErrScopeDenied
	}
	for _, item := range list {
		if item.number != w.cgNumber {
			continue
		}
		if int(item.pid) != w.PID || item.layer != 0 || item.bounds.Empty() {
			break
		}
		return item, nil
	}
	return darwinCGWindow{}, ErrWindowChanging
}

// darwinCGWindow is one entry of the window list of macOS.
type darwinCGWindow struct {
	number uint32
	pid    int32
	layer  int32
	bounds image.Rectangle
	title  string
}

// darwinAXWindowID names one window of one process for as long as it exists.
// The title is no part of it: a page or an editor renames its window while text
// is typed into it. The number comes from the window server, which gives every
// window its own, so a sibling with the same title, size and accessibility hash
// is still another window. Without a number there is no identity.
func darwinAXWindowID(pid int32, number uint32, hash uint64, identifier string) string {
	if pid <= 0 || number == 0 || hash == 0 {
		return ""
	}
	return windowIdentity("darwin-ax", strconv.Itoa(int(pid)), strconv.FormatUint(uint64(number), 10), strconv.FormatUint(hash, 16), identifier)
}

// errWindowAmbiguous: several windows of the app fit, and the title did not
// tell them apart. It can be the moment in which the title changes.
var errWindowAmbiguous = errors.New("AX window identity is ambiguous in CGWindowList")

// errWindowElsewhere: the app and the window server name different places. So
// they do while a window is dragged.
var errWindowElsewhere = errors.New("AX window is not corroborated by CGWindowList")

// windowNumbers remembers which number of the window server a window of an app
// had when both named the same place. The number stays with the window for as
// long as it exists and is not given to another one.
type windowNumbers struct {
	sync.Mutex
	known map[windowElement]uint32
}

type windowElement struct {
	pid  int32
	hash uint64
}

var restingWindows windowNumbers

func (w *windowNumbers) learn(pid int32, hash uint64, number uint32) {
	w.Lock()
	defer w.Unlock()
	if w.known == nil || len(w.known) >= 512 {
		w.known = map[windowElement]uint32{}
	}
	w.known[windowElement{pid, hash}] = number
}

// moved returns the entry of a known window wherever it is now.
func (w *windowNumbers) moved(items []darwinCGWindow, pid int32, hash uint64) (darwinCGWindow, bool) {
	w.Lock()
	number := w.known[windowElement{pid, hash}]
	w.Unlock()
	for _, item := range items {
		if number != 0 && item.number == number {
			return item, item.pid == pid && item.layer == 0 && !item.bounds.Empty()
		}
	}
	return darwinCGWindow{}, false
}

// matchDarwinWindow finds the entry of the window server for a window that
// accessibility described. The title only chooses between windows that lie at
// the same place.
func matchDarwinWindow(items []darwinCGWindow, pid int32, bounds image.Rectangle, title string) (darwinCGWindow, error) {
	var matches, titled []darwinCGWindow
	for _, item := range items {
		if item.pid != pid || item.layer != 0 || !darwinBoundsClose(item.bounds, bounds) {
			continue
		}
		matches = append(matches, item)
		// Browsers add their own name to the title for accessibility only.
		if title != "" && (item.title == title || item.title != "" && strings.HasPrefix(title, item.title+" - ")) {
			titled = append(titled, item)
		}
	}
	switch {
	case len(matches) == 0:
		return darwinCGWindow{}, errors.Join(ErrScopeDenied, errWindowElsewhere)
	case len(matches) == 1:
		return matches[0], nil
	case len(titled) == 1:
		return titled[0], nil
	}
	return darwinCGWindow{}, errors.Join(ErrScopeDenied, errWindowAmbiguous)
}

// firstDarwinWindow returns the first window of the app at this place in a list
// from front to back.
func firstDarwinWindow(frontToBack []darwinCGWindow, pid int32, bounds image.Rectangle) (darwinCGWindow, bool) {
	for _, item := range frontToBack {
		if item.pid == pid && item.layer == 0 && item.number != 0 && darwinBoundsClose(item.bounds, bounds) {
			return item, true
		}
	}
	return darwinCGWindow{}, false
}

func darwinBoundsClose(a, b image.Rectangle) bool {
	const tolerance = 2
	return absDarwin(a.Min.X-b.Min.X) <= tolerance &&
		absDarwin(a.Min.Y-b.Min.Y) <= tolerance &&
		absDarwin(a.Max.X-b.Max.X) <= tolerance &&
		absDarwin(a.Max.Y-b.Max.Y) <= tolerance
}

func absDarwin(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// frontWindowBounds returns the first ordinary window of one app in a list that
// runs from front to back. Menus, tips and overlays are on other layers. An app
// may be in front without any window, such as the Finder on an empty desktop.
func frontWindowBounds(frontToBack []darwinCGWindow, pid int32) (image.Rectangle, bool) {
	for _, item := range frontToBack {
		if item.pid == pid && item.layer == 0 && !item.bounds.Empty() {
			return item.bounds, true
		}
	}
	return image.Rectangle{}, false
}

// ownerOfPoint returns the window that takes a click at p. taking is the answer
// of the window server and decides. A window that it names and the list does not
// have, such as the desktop, is no target: nothing behind it takes its place.
// Without an answer, the first window there owns the point, also an overlay.
func ownerOfPoint(frontToBack []darwinCGWindow, taking uint32, p image.Point) (darwinCGWindow, bool) {
	for _, item := range frontToBack {
		if item.number != 0 && p.In(item.bounds) && (taking == 0 || item.number == taking) {
			return item, true
		}
		if item.number == 0 && taking == 0 && p.In(item.bounds) {
			return darwinCGWindow{}, false
		}
	}
	return darwinCGWindow{}, false
}

// windowOfApp returns the window that takes a click at p, but only when it is
// one of this app.
func windowOfApp(frontToBack []darwinCGWindow, taking uint32, pid int32, p image.Point) (uint32, bool) {
	item, ok := ownerOfPoint(frontToBack, taking, p)
	return item.number, ok && item.pid == pid
}
