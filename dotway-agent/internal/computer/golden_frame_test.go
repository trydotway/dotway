package computer

import (
	"testing"
)

func TestGoldenStandbyScope(t *testing.T) {
	doc := Window{Controllable: true, ScopeID: "word", WindowID: "doc", RootOwnerID: "doc", PID: 7, Bounds: Bounds{Width: 900, Height: 600}}
	change := func(edit func(*Window)) Window {
		w := doc
		edit(&w)
		return w
	}
	for name, tc := range map[string]struct {
		w    Window
		want bool
	}{
		"same":             {doc, true},
		"moved":            {change(func(w *Window) { w.X, w.Width = 40, 700 }), true},
		"owned dialog":     {change(func(w *Window) { w.WindowID = "save" }), true},
		"sibling document": {change(func(w *Window) { w.WindowID, w.RootOwnerID = "doc2", "doc2" }), false},
		"other app":        {change(func(w *Window) { w.ScopeID = "browser" }), false},
		"protected":        {change(func(w *Window) { w.Controllable = false }), false},
		"unidentified":     {change(func(w *Window) { w.ScopeID = "" }), false},
		"no root, new id":  {change(func(w *Window) { w.WindowID, w.RootOwnerID = "x", "" }), false},
	} {
		if got := sameIndicatorScope(doc, tc.w); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}
