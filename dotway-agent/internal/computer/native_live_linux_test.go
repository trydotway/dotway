//go:build linux && !android

package computer

import (
	"image"
	"image/png"
	"os"
	"testing"

	"github.com/jezek/xgb/xproto"
)

// TestX11LiveDesktopScopedCapture runs read-only against the current user's
// real X11 session (for example GNOME on Xorg). It never sends input and
// never approves a scope. With nothing approved, the scoped capture must be
// fully masked; with every controllable window allowed, the optional PNG is
// written privately for visual inspection.
func TestX11LiveDesktopScopedCapture(t *testing.T) {
	if os.Getenv("DOTWAY_TEST_X11_LIVE") != "1" {
		t.Skip("set DOTWAY_TEST_X11_LIVE=1 to inspect the current X11 desktop read-only")
	}
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	compositing, overlay, err := x.x11Compositing()
	if err != nil {
		t.Fatal(err)
	}
	stack, err := x.x11Stack(ctx, overlay)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("compositing=%v overlay=%#x visible_toplevels=%d", compositing, overlay, len(stack))
	for i, item := range stack {
		w := item.window
		framed := item.client != item.top
		t.Logf("#%02d top=%#x client=%#x framed=%v rect=%v depth=%d process=%q controllable=%v scoped=%v",
			i, item.top, item.client, framed, item.rect, item.depth, w.ProcessName, w.Controllable, w.ScopeID != "")
	}
	root, err := x.geometry(xproto.Drawable(x.root))
	if err != nil {
		t.Fatal(err)
	}
	backend := New().(ScopedDesktop)
	masked, err := backend.CaptureScoped(ctx, root, func(Window) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	if n := nonBlack(masked); n != 0 {
		t.Fatalf("nothing approved, but %d pixels are not masked", n)
	}
	t.Logf("nothing approved: %v fully masked", masked.Bounds().Size())
	all, err := backend.CaptureScoped(ctx, root, func(w Window) bool { return w.Controllable })
	if err != nil {
		t.Fatal(err)
	}
	b := all.Bounds()
	t.Logf("all controllable approved: non-black %d of %d pixels", nonBlack(all), b.Dx()*b.Dy())
	for _, item := range stack {
		w := item.window
		if !w.Controllable {
			continue
		}
		p := image.Pt(w.X+w.Width/2, w.Y+w.Height/2)
		hit, err := backend.WindowAt(ctx, p)
		t.Logf("WindowAt(%v) for %q -> same=%v process=%q err=%v", p, w.ProcessName, hit.WindowID == w.WindowID, hit.ProcessName, err)
	}
	if path := os.Getenv("DOTWAY_TEST_X11_LIVE_PNG"); path != "" {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, all); err != nil {
			t.Fatal(err)
		}
	}
}

func nonBlack(img image.Image) int {
	b := img.Bounds()
	n := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			if r|g|bl != 0 {
				n++
			}
		}
	}
	return n
}
