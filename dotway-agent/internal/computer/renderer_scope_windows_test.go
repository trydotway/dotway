package computer

import (
	"context"
	"errors"
	"image"
	"image/color"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestWindowsRendererSnapshotChangeFailsClosed(t *testing.T) {
	entry := approvedRendererChild{entry: foreignChildEntry{hwnd: 100, pid: 11, tid: 12, rect: image.Rect(0, 0, 100, 100)}, window: Window{PID: 11, ScopeID: "scope", WindowID: "a", Controllable: true}}
	before := windowsChildSnapshot{approved: []approvedRendererChild{entry}}
	if err := confirmWindowsChildSnapshot(before, before); err != nil {
		t.Fatal(err)
	}
	if err := confirmWindowsChildSnapshot(before, windowsChildSnapshot{}); !errors.Is(err, ErrWindowChanging) {
		t.Fatalf("revoked child: %v", err)
	}
	changed := entry
	changed.entry.rect.Max.X++
	if err := confirmWindowsChildSnapshot(before, windowsChildSnapshot{approved: []approvedRendererChild{changed}}); !errors.Is(err, ErrWindowChanging) {
		t.Fatalf("moved child: %v", err)
	}
}

func TestWGCVerifiedContentGeometry(t *testing.T) {
	frame := image.Rect(-1, -9, 2561, 1403)
	work := image.Rect(0, 0, 2560, 1402)
	for _, tc := range []struct {
		name        string
		frame, clip image.Rectangle
		size        wgcSize
		want        image.Rectangle
		ok          bool
	}{
		{"exact DWM", frame, work, wgcSize{2562, 1412}, frame, true},
		{"exact maximized work", frame, work, wgcSize{2560, 1402}, work, true},
		{"arbitrary size mismatch", frame, work, wgcSize{2559, 1402}, image.Rectangle{}, false},
		{"no independently verified clip", frame, image.Rectangle{}, wgcSize{2560, 1402}, image.Rectangle{}, false},
		{"clip outside frame", frame, image.Rect(-20, 0, 2540, 1402), wgcSize{2560, 1402}, image.Rectangle{}, false},
		{"empty content", frame, work, wgcSize{}, image.Rectangle{}, false},
		{"negative monitor", image.Rect(-1928, -8, 8, 1088), image.Rect(-1920, 0, 0, 1040), wgcSize{1920, 1040}, image.Rect(-1920, 0, 0, 1040), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := wgcContentBounds(tc.frame, tc.clip, tc.size)
			if tc.ok {
				if err != nil || got != tc.want {
					t.Fatalf("got %v %v want %v", got, err, tc.want)
				}
			} else if !errors.Is(err, ErrWindowChanging) {
				t.Fatalf("expected fail-closed, got %v %v", got, err)
			}
		})
	}
}

func TestWindowsForeignMaskOpaqueAndClipped(t *testing.T) {
	rect := image.Rect(-8, -6, 8, 10)
	img := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	white := color.RGBA{255, 255, 255, 255}
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < img.Bounds().Dx(); x++ {
			img.SetRGBA(x, y, white)
		}
	}
	maskForeignWindows(img, rect, []image.Rectangle{image.Rect(-20, -20, -4, 0), image.Rect(1, 1, 5, 5)}, []image.Rectangle{image.Rect(6, 8, 40, 40)})
	for _, pt := range []image.Point{image.Pt(0, 0), image.Pt(9, 7), image.Pt(15, 15)} {
		if got := img.RGBAAt(pt.X, pt.Y); got != (color.RGBA{0, 0, 0, 255}) {
			t.Fatalf("masked point %v = %v", pt, got)
		}
	}
	if got := img.RGBAAt(8, 6); got != white {
		t.Fatalf("unrelated pixels changed: %v", got)
	}
}

// TestNativeAuthorizedRendererCaptureDiagnostic is opt-in read-only QA for an
// already visible, explicitly authorized Chromium window. It never launches,
// focuses, types, saves screenshots or exposes pixels; only sample counts are
// recorded. It is not a substitute for the dedicated color/decoy fixture.
func TestNativeAuthorizedRendererCaptureDiagnostic(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_RENDERER_CAPTURE_QA") != "1" {
		t.Skip("requires explicit operator authorization for read-only foreground capture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := (winDesktop{}).CheckCaptureSession(ctx); err != nil {
		t.Fatal(err)
	}
	end, err := beginWindows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	initialForeground, _, _ := foregroundWindow.Call()
	hwnd := initialForeground
	if requested := os.Getenv("DOTWAY_NATIVE_RENDERER_CAPTURE_PID"); requested != "" {
		pid, parseErr := strconv.Atoi(requested)
		if parseErr != nil || pid <= 0 {
			t.Fatal("invalid explicitly authorized Chromium PID")
		}
		stack, err := windowsStack()
		if err != nil {
			t.Fatal(err)
		}
		var matches []windowsScopeLayer
		for _, layer := range stack {
			w := layer.window
			if w.PID == pid && w.Controllable && !w.Elevated && w.WindowID == w.RootOwnerID &&
				w.Width >= 800 && w.Height >= 500 &&
				(strings.EqualFold(w.ProcessName, "msedge.exe") ||
					strings.EqualFold(w.ProcessName, "chrome.exe") ||
					strings.EqualFold(w.ProcessName, "brave.exe")) {
				matches = append(matches, layer)
			}
		}
		if len(matches) != 1 {
			t.Skipf("explicit Chromium target is absent or ambiguous (matches=%d)", len(matches))
		}
		hwnd = matches[0].hwnd
	}
	w, err := describeWindowsWindow(hwnd, false)
	if err != nil || !w.Controllable || w.ScopeID == "" || w.WindowID == "" || w.Elevated {
		t.Skip("foreground is not an authorized controllable window")
	}
	if w.Width < 800 || w.Height < 500 {
		t.Skip("foreground is too small for the native renderer diagnostic")
	}
	owner, ownerOK := windowsProcess(uint32(w.PID))
	self, selfOK := windowsProcess(uint32(os.Getpid()))
	if !ownerOK || !selfOK || owner.sid != self.sid || owner.session != self.session {
		t.Skip("target is outside the current authorized Windows user/session")
	}
	item := windowsScopeLayer{hwnd: hwnd, window: w}
	rect := image.Rect(w.X, w.Y, w.X+w.Width, w.Y+w.Height)
	allow := func(candidate Window) bool {
		return candidate.Controllable && !candidate.Elevated && candidate.ScopeID == w.ScopeID
	}
	if expected := os.Getenv("DOTWAY_NATIVE_RENDERER_GOLDEN_TITLE"); expected != "" {
		if os.Getenv("DOTWAY_NATIVE_RENDERER_CAPTURE_PID") == "" || hwnd != initialForeground {
			t.Skip("pinned renderer is not foreground")
		}
		checkAuthorizedGoldenRenderer(t, ctx, item, expected, allow)
		return
	}
	snapshot, err := scopedWindowsChildSnapshot(item, allow)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.approved) == 0 {
		t.Skip("no independently approved D3D child in this native window")
	}
	t.Logf("process=%s independently_approved_renderers=%d masked_foreign_children=%d", w.ProcessName, len(snapshot.approved), len(snapshot.masked))
	if frame, err := windowsExtendedFrameBounds(hwnd); err == nil {
		t.Logf("hwnd=%v DWM=%v verified maximized work=%v", rect, frame, wgcMaximizedContentBounds(hwnd, frame))
	}
	for _, backend := range []struct {
		name    string
		capture func() (image.Image, error)
	}{
		{"PrintWindow", func() (image.Image, error) {
			return printScopedWindowWithGrant(item, rect, printWindowRenderFullContent, allow)
		}},
		{"WGC", func() (image.Image, error) {
			if !wgcEnabled() {
				return nil, ErrUnavailable
			}
			return captureScopedWindowWGCWithGrant(ctx, item, rect, allow)
		}},
	} {
		t.Run(backend.name, func(t *testing.T) {
			if backend.name == "WGC" && !wgcEnabled() {
				t.Skip("WGC fixture mode not enabled")
			}
			start := time.Now()
			img, err := backend.capture()
			if err != nil {
				t.Fatal(err)
			}
			if img.Bounds().Dx() != rect.Dx() || img.Bounds().Dy() != rect.Dy() {
				t.Fatal("unexpected capture geometry")
			}
			content := snapshot.approved[0].entry.rect.Intersect(rect).Sub(rect.Min).Intersect(img.Bounds())
			if content.Empty() {
				t.Fatal("approved renderer is outside captured geometry")
			}
			samples, nonblack := 0, 0
			for y := content.Min.Y + 4; y < content.Max.Y-4; y += 8 {
				for x := content.Min.X + 4; x < content.Max.X-4; x += 8 {
					r, g, b, _ := img.At(x, y).RGBA()
					samples++
					if r > 0x0800 || g > 0x0800 || b > 0x0800 {
						nonblack++
					}
				}
			}
			t.Logf("backend=%s renderer_samples=%d nonblack=%d elapsed=%v", backend.name, samples, nonblack, time.Since(start).Round(time.Millisecond))
			if nonblack == 0 {
				t.Fatal("no nonblack pixels in the approved renderer; capture content not qualified")
			}
			if err := reassertWindowsCaptureDPI(); err != nil {
				t.Fatal(err)
			}
			current, err := describeWindowsWindow(hwnd, false)
			if err != nil || current != w {
				t.Fatal("window identity changed during capture")
			}
			if foreground, _, _ := foregroundWindow.Call(); foreground != initialForeground {
				t.Fatal("foreground changed during diagnostic")
			}
			// Explicit denial of independent child approval must preserve the
			// original opaque mask, including on the former WGC crash path.
			var denied image.Image
			if backend.name == "WGC" {
				denied, err = captureScopedWindowWGC(ctx, item, rect)
			} else {
				denied, err = printScopedWindow(item, rect)
			}
			if err != nil {
				t.Fatal(err)
			}
			for y := content.Min.Y; y < content.Max.Y; y++ {
				for x := content.Min.X; x < content.Max.X; x++ {
					r, g, b, a := denied.At(x, y).RGBA()
					if r != 0 || g != 0 || b != 0 || a != 0xffff {
						t.Fatal("denied renderer pixel not opaque black")
					}
				}
			}
			t.Logf("backend=%s strict denied renderer mask verified", backend.name)

		})
	}
}

// Read-only diagnostic for a known bright QA page. Do not return content,
// activate another window, or infer failure from brightness in production.
func checkAuthorizedGoldenRenderer(t *testing.T, ctx context.Context, item windowsScopeLayer, title string, allow func(Window) bool) {
	desktop := winDesktop{}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	check := func() {
		current, err := desktop.ActiveWindow(ctx)
		if err != nil || current.Title != title {
			t.Fatal("QA title changed or unavailable")
		}
		current.Title = ""
		if current != item.window {
			t.Fatal("QA window changed")
		}
	}
	check()
	lease, err := desktop.BeginControl(ctx, ControlIndicatorRequest{Mode: ControlObserving})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := lease.Close(); err != nil {
			t.Error(err)
		}
	}()
	go func() {
		select {
		case <-lease.Stopped():
			cancel()
		case <-ctx.Done():
		}
	}()
	check()
	snapshot, err := scopedWindowsChildSnapshot(item, allow)
	if err != nil {
		t.Fatal(err)
	}
	approved := func(w Window) bool {
		if !allow(w) {
			return false
		}
		if w == item.window {
			return true
		}
		for _, child := range snapshot.approved {
			if child.window == w {
				return true
			}
		}
		return false
	}
	rect := item.window.Bounds.rectangle().Intersect(virtualWindowsBounds())
	mid := rect.Min.Add(rect.Size().Div(2))
	for _, region := range []image.Rectangle{rect, image.Rect(mid.X-160, mid.Y-100, mid.X+160, mid.Y+100)} {
		check()
		im, err := desktop.CaptureScoped(ctx, region, approved)
		if err != nil {
			t.Fatal(err)
		}
		check()
		n, bright := 0, 0
		for y := 0; y < region.Dy(); y += 8 {
			for x := 0; x < region.Dx(); x += 8 {
				r, g, b, _ := im.At(x, y).RGBA()
				n++
				if r > 0x800 || g > 0x800 || b > 0x800 {
					bright++
				}
			}
		}
		t.Logf("region=%v renderers=%d masked_children=%d samples=%d nonblack=%d", region, len(snapshot.approved), len(snapshot.masked), n, bright)
		if bright == 0 {
			t.Fatal("expected visible content on authorized QA page")
		}
	}
}
