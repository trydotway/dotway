//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"image"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/composite"
	"github.com/jezek/xgb/xproto"
)

func x11TestWindow(t *testing.T, x *xClient, parent xproto.Window, r image.Rectangle, rgb uint32, title string) xproto.Window {
	t.Helper()
	win, err := xproto.NewWindowId(x.conn)
	if err != nil {
		t.Fatal(err)
	}
	if err := xproto.CreateWindowChecked(x.conn, 0, win, parent, int16(r.Min.X), int16(r.Min.Y), uint16(r.Dx()), uint16(r.Dy()), 0,
		xproto.WindowClassInputOutput, 0, xproto.CwBackPixel|xproto.CwOverrideRedirect, []uint32{rgb, 1}).Check(); err != nil {
		t.Fatal(err)
	}
	if title != "" {
		if err := xproto.ChangePropertyChecked(x.conn, xproto.PropModeReplace, win, xproto.AtomWmName, xproto.AtomString, 8, uint32(len(title)), []byte(title)).Check(); err != nil {
			t.Fatal(err)
		}
	}
	if err := xproto.MapWindowChecked(x.conn, win).Check(); err != nil {
		t.Fatal(err)
	}
	if err := xproto.ClearAreaChecked(x.conn, false, win, 0, 0, 0, 0).Check(); err != nil {
		t.Fatal(err)
	}
	return win
}

func setWMState(t *testing.T, x *xClient, win xproto.Window) {
	t.Helper()
	atom, err := x.atom("WM_STATE", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := xproto.ChangePropertyChecked(x.conn, xproto.PropModeReplace, win, atom, atom, 32, 2, []byte{1, 0, 0, 0, 0, 0, 0, 0}).Check(); err != nil {
		t.Fatal(err)
	}
}

func rgbAt(img image.Image, x, y int) [3]uint8 {
	r, g, b, _ := img.At(img.Bounds().Min.X+x, img.Bounds().Min.Y+y).RGBA()
	return [3]uint8{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8)}
}

func allowOnly(ids ...string) func(Window) bool {
	return func(w Window) bool {
		for _, id := range ids {
			if w.WindowID == id {
				return true
			}
		}
		return false
	}
}

func TestX11CaptureScopedMasksUnapprovedWindows(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	approved := x11TestWindow(t, x, x.root, image.Rect(20, 20, 220, 120), 0xc81e1e, "approved")
	x11TestWindow(t, x, x.root, image.Rect(150, 70, 350, 170), 0x1e3cc8, "other")
	_ = xproto.GetInputFocus(x.conn).Reply // flush
	if _, err := xproto.GetInputFocus(x.conn).Reply(); err != nil {
		t.Fatal(err)
	}
	var d interface{} = New()
	scoped, ok := d.(ScopedDesktop)
	if !ok {
		t.Fatal("X11 backend does not provide isolated scoped capture")
	}
	img, err := scoped.CaptureScoped(ctx, image.Rect(0, 0, fixtureWidth, fixtureHeight), allowOnly(x11WindowID(approved)))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Size() != image.Pt(fixtureWidth, fixtureHeight) {
		t.Fatalf("bounds %v", img.Bounds())
	}
	for _, c := range []struct {
		x, y int
		want [3]uint8
	}{
		{30, 30, [3]uint8{0xc8, 0x1e, 0x1e}}, // approved, uncovered
		{200, 100, [3]uint8{0, 0, 0}},        // approved but covered by unapproved window
		{300, 150, [3]uint8{0, 0, 0}},        // unapproved window
		{500, 400, [3]uint8{0, 0, 0}},        // root background
	} {
		if got := rgbAt(img, c.x, c.y); got != c.want {
			t.Fatalf("pixel (%d,%d) = %v, want %v", c.x, c.y, got, c.want)
		}
	}
	// A sub-region keeps desktop coordinates for layers.
	sub, err := scoped.CaptureScoped(ctx, image.Rect(100, 50, 160, 90), allowOnly(x11WindowID(approved)))
	if err != nil || rgbAt(sub, 0, 0) != [3]uint8{0xc8, 0x1e, 0x1e} || rgbAt(sub, 59, 39) != [3]uint8{0, 0, 0} {
		t.Fatalf("sub-region capture: %v", err)
	}
	if _, err := scoped.CaptureScoped(ctx, image.Rect(-1, 0, 10, 10), allowOnly()); err == nil {
		t.Fatal("out-of-bounds region accepted")
	}
	calls := 0
	revoking := func(w Window) bool {
		if w.WindowID != x11WindowID(approved) {
			return false
		}
		calls++
		return calls == 1 // approved while rendering, revoked before return
	}
	if _, err := scoped.CaptureScoped(ctx, image.Rect(0, 0, fixtureWidth, fixtureHeight), revoking); !errors.Is(err, ErrScopeDenied) {
		t.Fatalf("revoked layer returned: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := scoped.CaptureScoped(cancelled, image.Rect(0, 0, 10, 10), allowOnly()); err == nil {
		t.Fatal("cancelled capture returned pixels")
	}
}

func TestX11ScopeUsesManagedClientBelowFrame(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	frame := x11TestWindow(t, x, x.root, image.Rect(40, 40, 260, 200), 0x404040, "frame")
	client := x11TestWindow(t, x, frame, image.Rect(10, 30, 210, 150), 0x22aa44, "client")
	setWMState(t, x, client)
	if got := x.x11ClientWindow(frame); got != client {
		t.Fatalf("client window = %d, want %d", got, client)
	}
	backend := New().(ScopedDesktop)
	w, err := backend.WindowAt(ctx, image.Pt(100, 120))
	if err != nil || w.WindowID != x11WindowID(client) || w.Bounds != (Bounds{X: 50, Y: 70, Width: 200, Height: 120}) {
		t.Fatalf("WindowAt client = %+v, %v", w, err)
	}
	if _, err := backend.WindowAt(ctx, image.Pt(45, 45)); !errors.Is(err, ErrScopeDenied) {
		t.Fatalf("frame decoration outside client accepted: %v", err)
	}
	img, err := backend.CaptureScoped(ctx, image.Rect(0, 0, fixtureWidth, fixtureHeight), allowOnly(x11WindowID(client)))
	if err != nil {
		t.Fatal(err)
	}
	if rgbAt(img, 100, 120) != [3]uint8{0x22, 0xaa, 0x44} || rgbAt(img, 45, 45) != [3]uint8{0x40, 0x40, 0x40} {
		t.Fatalf("framed client pixels: %v %v", rgbAt(img, 100, 120), rgbAt(img, 45, 45))
	}
}

// The test acts as a compositing manager with manual redirection: windows are
// never painted to the screen, so correct pixels can only come from each
// approved window's own pixmap, and the overlay window must not mask them.
func TestX11CaptureScopedUsesCompositePixmaps(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	if err := composite.Init(x.conn); err != nil {
		t.Skip("Composite extension unavailable")
	}
	owner, err := xproto.NewWindowId(x.conn)
	if err != nil {
		t.Fatal(err)
	}
	if err := xproto.CreateWindowChecked(x.conn, 0, owner, x.root, 0, 0, 1, 1, 0, xproto.WindowClassInputOutput, 0, 0, nil).Check(); err != nil {
		t.Fatal(err)
	}
	selection, err := x.atom("_NET_WM_CM_S0", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := xproto.SetSelectionOwnerChecked(x.conn, owner, selection, xproto.TimeCurrentTime).Check(); err != nil {
		t.Fatal(err)
	}
	if err := composite.RedirectSubwindowsChecked(x.conn, x.root, composite.RedirectManual).Check(); err != nil {
		t.Fatal(err)
	}
	if _, err := composite.GetOverlayWindow(x.conn, x.root).Reply(); err != nil {
		t.Fatal(err)
	}
	approved := x11TestWindow(t, x, x.root, image.Rect(20, 20, 220, 120), 0xc81e1e, "approved")
	x11TestWindow(t, x, x.root, image.Rect(150, 70, 350, 170), 0x1e3cc8, "other")
	if _, err := xproto.GetInputFocus(x.conn).Reply(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	img, err := New().(ScopedDesktop).CaptureScoped(ctx, image.Rect(0, 0, fixtureWidth, fixtureHeight), allowOnly(x11WindowID(approved)))
	if err != nil {
		t.Fatal(err)
	}
	if got := rgbAt(img, 30, 30); got != [3]uint8{0xc8, 0x1e, 0x1e} {
		t.Fatalf("approved redirected window = %v", got)
	}
	if got := rgbAt(img, 300, 150); got != [3]uint8{0, 0, 0} {
		t.Fatalf("unapproved redirected window = %v", got)
	}
	if got := rgbAt(img, 200, 100); got != [3]uint8{0, 0, 0} {
		t.Fatalf("covered part of approved window = %v", got)
	}
}

// Mutter with mutter-x11-frames redirects the managed client separately from
// its frame, so the frame pixmap keeps stale client pixels. The capture must
// read the client's own pixmap for the client area.
func TestX11CaptureScopedReadsSeparatelyRedirectedClient(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	if err := composite.Init(x.conn); err != nil {
		t.Skip("Composite extension unavailable")
	}
	owner, err := xproto.NewWindowId(x.conn)
	if err != nil {
		t.Fatal(err)
	}
	if err := xproto.CreateWindowChecked(x.conn, 0, owner, x.root, 0, 0, 1, 1, 0, xproto.WindowClassInputOutput, 0, 0, nil).Check(); err != nil {
		t.Fatal(err)
	}
	selection, err := x.atom("_NET_WM_CM_S0", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := xproto.SetSelectionOwnerChecked(x.conn, owner, selection, xproto.TimeCurrentTime).Check(); err != nil {
		t.Fatal(err)
	}
	if err := composite.RedirectSubwindowsChecked(x.conn, x.root, composite.RedirectManual).Check(); err != nil {
		t.Fatal(err)
	}
	if _, err := composite.GetOverlayWindow(x.conn, x.root).Reply(); err != nil {
		t.Fatal(err)
	}
	frame := x11TestWindow(t, x, x.root, image.Rect(40, 40, 260, 200), 0x404040, "frame")
	client := x11TestWindow(t, x, frame, image.Rect(10, 30, 210, 150), 0x22aa44, "client")
	setWMState(t, x, client)
	if _, err := xproto.GetInputFocus(x.conn).Reply(); err != nil {
		t.Fatal(err)
	}
	if err := composite.RedirectWindowChecked(x.conn, client, composite.RedirectManual).Check(); err != nil {
		t.Fatal(err)
	}
	// New client pixels now reach only the client's own pixmap.
	if err := xproto.ChangeWindowAttributesChecked(x.conn, client, xproto.CwBackPixel, []uint32{0xaa2244}).Check(); err != nil {
		t.Fatal(err)
	}
	if err := xproto.ClearAreaChecked(x.conn, false, client, 0, 0, 0, 0).Check(); err != nil {
		t.Fatal(err)
	}
	if _, err := xproto.GetInputFocus(x.conn).Reply(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	img, err := New().(ScopedDesktop).CaptureScoped(ctx, image.Rect(0, 0, fixtureWidth, fixtureHeight), allowOnly(x11WindowID(client)))
	if err != nil {
		t.Fatal(err)
	}
	if got := rgbAt(img, 100, 120); got != [3]uint8{0xaa, 0x22, 0x44} {
		t.Fatalf("client area = %v, want current client pixels", got)
	}
	if got := rgbAt(img, 45, 45); got != [3]uint8{0x40, 0x40, 0x40} {
		t.Fatalf("frame area = %v", got)
	}
}

func setX11WindowType(t *testing.T, x *xClient, win xproto.Window, name string) {
	t.Helper()
	property, err := x.atom("_NET_WM_WINDOW_TYPE", false)
	if err != nil {
		t.Fatal(err)
	}
	value, err := x.atom(name, false)
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 4)
	xgb.Put32(data, uint32(value))
	if err := xproto.ChangePropertyChecked(x.conn, xproto.PropModeReplace, win, property, xproto.AtomAtom, 32, 1, data).Check(); err != nil {
		t.Fatal(err)
	}
}

// FR-045: the panel/dock and the desktop background are masked by default and
// shown only under the owner's visible policy. They never become approved
// pixels for a scope and other unapproved windows stay masked either way.
func TestX11ShellSurfacePolicy(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	if err := xproto.ChangeWindowAttributesChecked(x.conn, x.root, xproto.CwBackPixel, []uint32{0x336699}).Check(); err != nil {
		t.Fatal(err)
	}
	if err := xproto.ClearAreaChecked(x.conn, false, x.root, 0, 0, 0, 0).Check(); err != nil {
		t.Fatal(err)
	}
	approved := x11TestWindow(t, x, x.root, image.Rect(20, 60, 220, 160), 0xc81e1e, "approved")
	panel := x11TestWindow(t, x, x.root, image.Rect(0, 0, fixtureWidth, 30), 0x2a2a2a, "panel")
	setX11WindowType(t, x, panel, "_NET_WM_WINDOW_TYPE_DOCK")
	normal := x11TestWindow(t, x, x.root, image.Rect(300, 60, 400, 160), 0x1e3cc8, "other")
	setX11WindowType(t, x, normal, "_NET_WM_WINDOW_TYPE_NORMAL")
	if _, err := xproto.GetInputFocus(x.conn).Reply(); err != nil {
		t.Fatal(err)
	}
	scoped := New().(ScopedDesktop)
	region := image.Rect(0, 0, fixtureWidth, fixtureHeight)
	allow := allowOnly(x11WindowID(approved))
	for _, c := range []struct {
		name              string
		ctx               context.Context
		panel, background [3]uint8
	}{
		{"default", ctx, [3]uint8{0, 0, 0}, [3]uint8{0, 0, 0}},
		{"masked", WithShellSurfaces(ctx, false), [3]uint8{0, 0, 0}, [3]uint8{0, 0, 0}},
		{"visible", WithShellSurfaces(ctx, true), [3]uint8{0x2a, 0x2a, 0x2a}, [3]uint8{0x33, 0x66, 0x99}},
	} {
		img, err := scoped.CaptureScoped(c.ctx, region, allow)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := rgbAt(img, 30, 70); got != [3]uint8{0xc8, 0x1e, 0x1e} {
			t.Fatalf("%s: approved window = %v", c.name, got)
		}
		if got := rgbAt(img, 10, 10); got != c.panel {
			t.Fatalf("%s: panel = %v, want %v", c.name, got, c.panel)
		}
		if got := rgbAt(img, 500, 400); got != c.background {
			t.Fatalf("%s: desktop background = %v, want %v", c.name, got, c.background)
		}
		if got := rgbAt(img, 350, 100); got != [3]uint8{0, 0, 0} {
			t.Fatalf("%s: unapproved normal window = %v", c.name, got)
		}
	}
	// A dock stays an uncontrollable input target even when it is shown.
	if w, err := scoped.WindowAt(WithShellSurfaces(ctx, true), image.Pt(10, 10)); err == nil && w.Controllable {
		t.Fatalf("visible dock became an input target: %+v", w)
	}
}
