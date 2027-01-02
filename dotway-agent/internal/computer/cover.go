package computer

import (
	"context"
	"image"
	"slices"
)

// CoverJudge is asked when ControlAt names another control than the one a click
// is meant for. Most programs answer ControlAt from what they paint, and then
// something really is in front. Browsers do not always: Chromium answers from
// the boxes of its tree and passes over a menu that lies outside the box of its
// parent and names what lies below; Firefox names one of its own panels as a
// whole, or what lies below it, and not the button in it.
type CoverJudge interface {
	// InFront tells whether c, a control of w, is in front at p although
	// ControlAt named under there. It is true only with evidence for it, so
	// false means that c may be covered. It only reads.
	InFront(ctx context.Context, w Window, c, under Control, p image.Point) (bool, error)
}

const (
	frameworkChromium = "Chrome" // UIA FrameworkId, also of Edge and Electron
	frameworkFirefox  = "Gecko"

	panelEdge = 64 // shadow and arrow of a panel, both sides together
)

type placeOwner int

const (
	frontOther placeOwner = iota // of another program, or not known
	frontPage                    // the part of the window that shows its page
	frontPanel                   // a window that this one owns, of the same process
)

// overlayRoles are the ARIA roles of what pages show over the rest of a page.
var overlayRoles = []string{"alert", "alertdialog", "dialog", "listbox", "menu", "status", "tooltip"}

type coverNode struct {
	box    image.Rectangle
	aria   string
	page   bool   // the document
	parent string // ID; "" for the last one that was read
}

// coverView is what the program and Windows say about one place. The zero value
// denies.
type coverView struct {
	framework string // of the target
	front     placeOwner
	panel     image.Rectangle // the window in front, for frontPanel
	complete  bool            // all controls in sight were read
	point     image.Point
	nodes     map[string]coverNode // the controls in holds and all around them
	holds     []string             // IDs of the controls whose box holds the point, in the order of the tree
	target    string
	under     string // what ControlAt named
	focus     string // the control with the keyboard
}

// around lists what holds the control in the tree, the nearest first. It ends
// at the page.
func (v coverView) around(id string) []string {
	var out []string
	for at, ok := v.nodes[id]; ok && !at.page && at.parent != "" && len(out) < coverLevels; at, ok = v.nodes[at.parent] {
		out = append(out, at.parent)
	}
	return out
}

// coverLevels bounds the way from a control up to its page.
const coverLevels = 96

func (v coverView) within(id, part string) bool {
	return id != "" && (id == part || slices.Contains(v.around(part), id))
}

func (v coverView) inFront() bool {
	if !v.complete || v.target == "" || v.under == "" || !slices.Contains(v.holds, v.target) || v.within(v.target, v.under) {
		return false
	}
	switch v.framework {
	case frameworkChromium:
		return v.front == frontPage && v.popupInFront()
	case frameworkFirefox:
		return v.front == frontPanel && v.panelInFront()
	}
	return false
}

// popupInFront judges a control in a part of the page that is shown outside the
// box of its parent, like the menu of most web frameworks. Such a part is placed
// on its own, so it lies over the ordinary content of the page. It can still be
// under another part like this, or under a dialog.
func (v coverView) popupInFront() bool {
	path := v.around(v.target)
	if len(path) == 0 || !v.nodes[path[len(path)-1]].page {
		return false
	}
	popup, apart := v.target, false
	for _, id := range path {
		if !v.point.In(v.nodes[id].box) {
			apart = true
			break
		}
		popup = id
	}
	if !apart {
		return false // the browser would have come to the target; it saw something over it
	}
	known, passed, flowLater := slices.Contains(path, v.under), false, false
	for _, id := range v.holds {
		if id == v.target {
			passed = true
			continue
		}
		out := v.around(id)
		if len(out) == 0 || !v.nodes[out[len(out)-1]].page || slices.Contains(path, id) || slices.Contains(out, v.target) {
			continue // around the page, around the target or a part of it
		}
		known = known || id == v.under
		if v.within(popup, id) {
			if passed {
				return false // later in the same menu
			}
			continue
		}
		for _, part := range append([]string{id}, out...) {
			if slices.Contains(path, part) {
				break // from here on it is the way of the target, too
			}
			if n := v.nodes[part]; !v.point.In(n.box) || slices.Contains(overlayRoles, n.aria) {
				return false // another menu or a dialog, whichever is in front
			}
		}
		flowLater = flowLater || passed
	}
	// Content that comes later in the tree could be painted later. A menu that
	// has the keyboard is what the person works in, so it is in front.
	return known && (!flowLater || v.within(popup, v.focus))
}

// panelInFront judges a control in a panel that is a window of its own. Windows
// itself says that this window is in front at the point.
func (v coverView) panelInFront() bool {
	panel, path := "", v.around(v.target)
	for _, id := range path {
		if fillsPanel(v.nodes[id].box, v.panel) {
			panel = id
		}
	}
	if panel == "" || v.within(panel, v.under) && !slices.Contains(path, v.under) {
		return false // another part of the panel was named, so that was looked at
	}
	passed := false
	for _, id := range v.holds {
		if id == v.target {
			passed = true
		} else if passed && v.within(panel, id) && !v.within(v.target, id) {
			return false
		}
	}
	return true
}

// fillsPanel tells whether box is the panel that a window of its own shows.
func fillsPanel(box, window image.Rectangle) bool {
	return !box.Empty() && box.In(window.Inset(-2)) &&
		window.Dx()-box.Dx() <= panelEdge && window.Dy()-box.Dy() <= panelEdge
}
