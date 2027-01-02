package computer

import (
	"image"
	"maps"
	"slices"
	"testing"
)

// claudeMenu is the menu "Add" of claude.ai as Edge 159 described it on
// 2026-12-31: the menu belongs to the toolbar in the tree, but is shown below
// it, over cards that come later in the tree. ControlAt named a card.
func claudeMenu() coverView {
	page := image.Rect(0, 0, 1920, 1043)
	return coverView{
		framework: frameworkChromium, front: frontPage, complete: true, point: image.Pt(1717, 351),
		nodes: map[string]coverNode{
			"document": {box: page, page: true},
			"main":     {box: page, aria: "main", parent: "document"},
			"toolbar":  {box: image.Rect(430, 0, 1900, 194), parent: "main"},
			"portal":   {parent: "toolbar"},
			"menu":     {box: image.Rect(1570, 287, 1860, 550), aria: "menu", parent: "portal"},
			"item":     {box: image.Rect(1580, 332, 1854, 371), aria: "menuitem", parent: "menu"},
			"words":    {box: image.Rect(1627, 338, 1840, 366), parent: "item"},
			"plugins":  {box: image.Rect(610, 327, 1862, 765), parent: "main"},
			"card":     {box: image.Rect(593, 340, 1878, 530), aria: "button", parent: "plugins"},
		},
		holds:  []string{"document", "main", "menu", "item", "words", "plugins", "card"},
		target: "item", under: "plugins", focus: "menu",
	}
}

// micPanel is the question for the microphone as Firefox 161 described it on
// 2026-12-31: a window of its own. ControlAt named the panel, not its button.
func micPanel() coverView {
	return coverView{
		framework: frameworkFirefox, front: frontPanel, panel: image.Rect(370, 110, 849, 309), complete: true, point: image.Pt(669, 263),
		nodes: map[string]coverNode{
			"window": {box: image.Rect(13, 0, 1513, 1200)},
			"panel":  {box: image.Rect(370, 110, 849, 309), aria: "alert", parent: "window"},
			"box":    {box: image.Rect(608, 239, 730, 287), aria: "generic", parent: "panel"},
			"allow":  {box: image.Rect(608, 239, 730, 287), aria: "button", parent: "box"},
			"label":  {box: image.Rect(624, 253, 714, 273), parent: "allow"},
			"page":   {box: image.Rect(13, 127, 1513, 1200), page: true, parent: "window"},
			"card":   {box: image.Rect(43, 157, 1093, 352), parent: "page"},
		},
		holds:  []string{"window", "panel", "allow", "label", "page", "card"},
		target: "allow", under: "panel",
	}
}

func TestCoverOfABrowser(t *testing.T) {
	put := func(v *coverView, id string, after string, n coverNode) {
		v.nodes[id] = n
		v.holds = slices.Insert(v.holds, slices.Index(v.holds, after)+1, id)
	}
	over := image.Rect(1500, 300, 1900, 400)
	for name, test := range map[string]struct {
		view   func() coverView
		change func(*coverView)
		want   bool
	}{
		"a menu over cards":           {claudeMenu, func(*coverView) {}, true},
		"the page itself was named":   {claudeMenu, func(v *coverView) { v.under = "document" }, true},
		"the keyboard is in the item": {claudeMenu, func(v *coverView) { v.focus = "words" }, true},
		"last in the tree, without keyboard": {claudeMenu, func(v *coverView) {
			v.focus = ""
			v.holds = []string{"document", "main", "plugins", "card", "menu", "item", "words"}
		}, true},
		"cards later, keyboard elsewhere": {claudeMenu, func(v *coverView) { v.focus = "card" }, false},
		"cards later, keyboard unknown":   {claudeMenu, func(v *coverView) { v.focus = "" }, false},
		"dialog over the menu":            {claudeMenu, func(v *coverView) { put(v, "dialog", "card", coverNode{box: over, aria: "dialog", parent: "main"}) }, false},
		"dialog earlier in the tree":      {claudeMenu, func(v *coverView) { put(v, "dialog", "main", coverNode{box: over, aria: "dialog", parent: "main"}) }, false},
		"in a dialog over the menu":       {claudeMenu, func(v *coverView) { v.nodes["plugins"] = coverNode{box: over, aria: "dialog", parent: "main"} }, false},
		"a message over the menu": {claudeMenu, func(v *coverView) {
			put(v, "message", "card", coverNode{box: over, aria: "status", parent: "document"})
		}, false},
		"a second part placed on its own": {claudeMenu, func(v *coverView) {
			v.nodes["box"] = coverNode{parent: "document"}
			put(v, "other", "card", coverNode{box: over, parent: "box"})
		}, false},
		"later in the same menu":         {claudeMenu, func(v *coverView) { put(v, "submenu", "words", coverNode{box: over, parent: "menu"}) }, false},
		"earlier in the same menu":       {claudeMenu, func(v *coverView) { put(v, "back", "menu", coverNode{box: over, parent: "menu"}) }, true},
		"the target is ordinary content": {claudeMenu, func(v *coverView) { v.target, v.under, v.focus = "card", "item", "card" }, false},
		"the browser would have come to it": {claudeMenu, func(v *coverView) {
			n := v.nodes["portal"]
			n.box = image.Rect(0, 0, 1920, 1043)
			v.nodes["portal"] = n
			n = v.nodes["toolbar"]
			n.box = image.Rect(0, 0, 1920, 1043)
			v.nodes["toolbar"] = n
		}, false},
		"an answer that is not in the tree":     {claudeMenu, func(v *coverView) { v.under = "elsewhere" }, false},
		"another program in front":              {claudeMenu, func(v *coverView) { v.front = frontOther }, false},
		"a window of the browser over the page": {claudeMenu, func(v *coverView) { v.front = frontPanel }, false},
		"too many controls":                     {claudeMenu, func(v *coverView) { v.complete = false }, false},
		"another framework":                     {claudeMenu, func(v *coverView) { v.framework = "WPF" }, false},
		"not in a page":                         {claudeMenu, func(v *coverView) { n := v.nodes["document"]; n.page = false; v.nodes["document"] = n }, false},

		"a panel over the page": {micPanel, func(*coverView) {}, true},
		"the window was named":  {micPanel, func(v *coverView) { v.under = "window" }, true},
		"the page was named":    {micPanel, func(v *coverView) { v.under = "card" }, true},
		"a part of the panel named": {micPanel, func(v *coverView) {
			put(v, "note", "label", coverNode{box: v.panel, parent: "panel"})
			v.under = "note"
		}, false},
		"later in the same panel":     {micPanel, func(v *coverView) { put(v, "note", "label", coverNode{box: v.nodes["allow"].box, parent: "panel"}) }, false},
		"not in the panel in front":   {micPanel, func(v *coverView) { v.panel = image.Rect(600, 200, 1400, 900) }, false},
		"the target is below a panel": {micPanel, func(v *coverView) { v.target, v.under = "card", "window" }, false},
		"no panel in front":           {micPanel, func(v *coverView) { v.front = frontOther }, false},
		"panel, too many controls":    {micPanel, func(v *coverView) { v.complete = false }, false},
	} {
		v := test.view()
		v.nodes = maps.Clone(v.nodes)
		if test.change(&v); v.inFront() != test.want {
			t.Errorf("%s: in front = %v", name, !test.want)
		}
	}
	if (coverView{}).inFront() {
		t.Error("no evidence is evidence")
	}
}

func TestFillsPanel(t *testing.T) {
	window := image.Rect(100, 100, 500, 400)
	for box, want := range map[image.Rectangle]bool{
		window:                         true,
		image.Rect(110, 108, 490, 390): true,
		image.Rect(150, 150, 300, 200): false,
		image.Rect(100, 100, 500, 420): false,
		{}:                             false,
	} {
		if fillsPanel(box, window) != want {
			t.Errorf("%v in %v: want %v", box, window, want)
		}
	}
}
