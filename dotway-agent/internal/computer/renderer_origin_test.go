package computer

import "testing"

func TestRendererOriginApproval(t *testing.T) {
	parent := Window{PID: 10, ProcessName: "ego.exe", ScopeID: "app", WindowID: "window", Controllable: true}
	child := Window{PID: 11, ProcessName: "ego.exe", ScopeID: "app", WindowID: "renderer", Controllable: true}
	origin := rendererOrigin{ownerStarted: 100, started: 200, spawnerPID: 10, sameUser: true, attached: true, capturable: true}
	granted := func(w Window) bool { return w.ScopeID == "app" }
	if !independentlyApprovedRenderer(parent, child, chromiumRendererClass, origin, granted) {
		t.Fatal("content of the granted window was rejected")
	}
	// Elevated browser windows are legal when both native windows were
	// independently verified as controllable under the same owner authority.
	pHigh, cHigh := parent, child
	pHigh.Elevated, cHigh.Elevated = true, true
	if !independentlyApprovedRenderer(pHigh, cHigh, chromiumRendererClass, origin, granted) {
		t.Fatal("owner-authorized elevated browser renderer was rejected")
	}
	// Chromium always starts its GPU process with a restricted token. In a
	// session of the built-in Administrator the browser is elevated and that
	// process is not (measured with Edge on Windows 11 on 2026-12-25).
	cHigh.Elevated = false
	if !independentlyApprovedRenderer(pHigh, cHigh, chromiumRendererClass, origin, granted) {
		t.Fatal("the sandboxed renderer of an elevated browser was rejected")
	}
	// Firefox draws in a GPU process of its own, too, under another class name
	// (measured with Firefox on Windows 11 on 2026-12-31: elevated window,
	// renderer not elevated, created by the process of the window).
	pFox, cFox := pHigh, cHigh
	pFox.ProcessName, cFox.ProcessName = "firefox.exe", "firefox.exe"
	if !independentlyApprovedRenderer(pFox, cFox, "MozillaCompositorWindowClass", origin, granted) {
		t.Fatal("content of a granted Firefox window was rejected")
	}
	if independentlyApprovedRenderer(pFox, cFox, "MozillaCompositorWindowClass", rendererOrigin{}, granted) {
		t.Fatal("a Firefox surface was approved without evidence")
	}
	// Fewer rights are no evidence: everything else still has to hold.
	for name, o := range map[string]rendererOrigin{
		"no evidence":       {},
		"created elsewhere": {ownerStarted: 100, started: 200, spawnerPID: 12, sameUser: true, attached: true, capturable: true},
		"other user":        {ownerStarted: 100, started: 200, spawnerPID: 10, attached: true, capturable: true},
		"nested":            {ownerStarted: 100, started: 200, spawnerPID: 10, sameUser: true, capturable: true},
		"protected":         {ownerStarted: 100, started: 200, spawnerPID: 10, sameUser: true, attached: true},
	} {
		if independentlyApprovedRenderer(pHigh, cHigh, chromiumRendererClass, o, granted) {
			t.Errorf("elevated window, %s: approved a surface without full evidence", name)
		}
	}
	// The rule follows the process tree, so no executable name is special.
	for _, name := range []string{"msedge.exe", "Zalo.exe", "unheard-of.exe"} {
		p, c := parent, child
		p.ProcessName, c.ProcessName = name, name
		if !independentlyApprovedRenderer(p, c, chromiumRendererClass, origin, granted) {
			t.Fatalf("%s rejected by name", name)
		}
		if independentlyApprovedRenderer(p, c, chromiumRendererClass, rendererOrigin{}, granted) {
			t.Fatalf("%s approved without evidence", name)
		}
	}
	for name, change := range map[string]func(p, c *Window, o *rendererOrigin, class *string, allow *func(Window) bool){
		"no grant check": func(_, _ *Window, _ *rendererOrigin, _ *string, allow *func(Window) bool) { *allow = nil },
		"grant revoked": func(_, _ *Window, _ *rendererOrigin, _ *string, allow *func(Window) bool) {
			*allow = func(Window) bool { return false }
		},
		"only window granted": func(_, _ *Window, _ *rendererOrigin, _ *string, allow *func(Window) bool) {
			*allow = func(w Window) bool { return w.WindowID == "window" }
		},
		"only renderer granted": func(_, _ *Window, _ *rendererOrigin, _ *string, allow *func(Window) bool) {
			*allow = func(w Window) bool { return w.WindowID == "renderer" }
		},
		"other class": func(_, _ *Window, _ *rendererOrigin, class *string, _ *func(Window) bool) {
			*class = "Chrome_WidgetWin_1"
		},
		"other executable":      func(_, c *Window, _ *rendererOrigin, _ *string, _ *func(Window) bool) { c.ScopeID = "other" },
		"other process name":    func(_, c *Window, _ *rendererOrigin, _ *string, _ *func(Window) bool) { c.ProcessName = "decoy.exe" },
		"unidentified window":   func(p, c *Window, _ *rendererOrigin, _ *string, _ *func(Window) bool) { p.ScopeID, c.ScopeID = "", "" },
		"unknown window handle": func(p, _ *Window, _ *rendererOrigin, _ *string, _ *func(Window) bool) { p.WindowID = "" },
		"elevated renderer":     func(_, c *Window, _ *rendererOrigin, _ *string, _ *func(Window) bool) { c.Elevated = true },
		"protected renderer":    func(_, c *Window, _ *rendererOrigin, _ *string, _ *func(Window) bool) { c.Controllable = false },
		"protected window":      func(p, _ *Window, _ *rendererOrigin, _ *string, _ *func(Window) bool) { p.Controllable = false },
		"same process":          func(_, c *Window, _ *rendererOrigin, _ *string, _ *func(Window) bool) { c.PID = 10 },
		"created elsewhere":     func(_, _ *Window, o *rendererOrigin, _ *string, _ *func(Window) bool) { o.spawnerPID = 12 },
		"reused creator PID":    func(_, _ *Window, o *rendererOrigin, _ *string, _ *func(Window) bool) { o.ownerStarted = 300 },
		"ambiguous start time":  func(_, _ *Window, o *rendererOrigin, _ *string, _ *func(Window) bool) { o.ownerStarted = 200 },
		"unknown owner start":   func(_, _ *Window, o *rendererOrigin, _ *string, _ *func(Window) bool) { o.ownerStarted = 0 },
		"other user or session": func(_, _ *Window, o *rendererOrigin, _ *string, _ *func(Window) bool) { o.sameUser = false },
		"nested or other root":  func(_, _ *Window, o *rendererOrigin, _ *string, _ *func(Window) bool) { o.attached = false },
		"capture protection":    func(_, _ *Window, o *rendererOrigin, _ *string, _ *func(Window) bool) { o.capturable = false },
		"queries failed":        func(_, _ *Window, o *rendererOrigin, _ *string, _ *func(Window) bool) { *o = rendererOrigin{} },
	} {
		for _, known := range []string{chromiumRendererClass, "MozillaCompositorWindowClass"} {
			p, c, o, class, allow := parent, child, origin, known, granted
			change(&p, &c, &o, &class, &allow)
			if independentlyApprovedRenderer(p, c, class, o, allow) {
				t.Errorf("%s, %s: approved a surface without full evidence", known, name)
			}
		}
	}
}
