package computer

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func nativeCaptureSource(t *testing.T, name string) string {
	t.Helper()
	_, current, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate native capture policy test source")
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(current), name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

func assertNoExternalCaptureProcess(t *testing.T, name, source string) {
	t.Helper()
	for _, forbidden := range []string{
		"os/exec",
		"exec.Command",
		"/usr/sbin/screencapture",
		"gnome-screenshot",
		"grim ",
		"scrot ",
		"xwd ",
	} {
		if strings.Contains(source, forbidden) {
			t.Fatalf("%s contains prohibited external capture process token %q", name, forbidden)
		}
	}
}

func assertPreferredBeforeFallback(t *testing.T, name, source, preferred, fallback string) {
	t.Helper()
	p := strings.Index(source, preferred)
	f := strings.Index(source, fallback)
	if p < 0 || f < 0 {
		t.Fatalf("%s missing capture policy tokens preferred=%q fallback=%q", name, preferred, fallback)
	}
	if p >= f {
		t.Fatalf("%s capture priority regressed: %q must appear before %q", name, preferred, fallback)
	}
}

func TestNativeCapturePolicyPrefersInProcessOSAPIs(t *testing.T) {
	windowsBackend := nativeCaptureSource(t, "backend_windows.go")
	windowsDXGI := nativeCaptureSource(t, "dxgi_capture_windows.go")
	darwinBackend := nativeCaptureSource(t, "backend_darwin.go")
	darwinSCK := nativeCaptureSource(t, "sck_darwin.go")
	linuxCapture := nativeCaptureSource(t, "capture_linux.go")
	linuxFast := nativeCaptureSource(t, "x11_fast_capture_linux.go")

	for name, source := range map[string]string{
		"backend_windows.go":        windowsBackend,
		"dxgi_capture_windows.go":   windowsDXGI,
		"backend_darwin.go":         darwinBackend,
		"sck_darwin.go":             darwinSCK,
		"capture_linux.go":          linuxCapture,
		"x11_fast_capture_linux.go": linuxFast,
	} {
		assertNoExternalCaptureProcess(t, name, source)
	}

	assertPreferredBeforeFallback(
		t,
		"backend_windows.go",
		windowsBackend[strings.Index(windowsBackend, "func (winDesktop) CaptureNative"):],
		"dxgiCaptureEnabled() && dxgiRuntimeAvailable()",
		"captureWindows(ctx, region, true)",
	)
	if !strings.Contains(windowsDXGI, "dxgiOutput1DuplicateOutput") ||
		!strings.Contains(windowsDXGI, ".acquireNextFrame(") ||
		!strings.Contains(nativeCaptureSource(t, "dxgi_dirty_windows.go"), "dxgiDupAcquireNextFrame") {
		t.Fatal("Windows native capture no longer proves DXGI Desktop Duplication acquisition")
	}

	darwinCaptureStart := strings.Index(darwinBackend, "func (quartzDesktop) capture(")
	if darwinCaptureStart < 0 {
		t.Fatal("macOS capture router missing")
	}
	assertPreferredBeforeFallback(
		t,
		"backend_darwin.go",
		darwinBackend[darwinCaptureStart:],
		"sckDisplayCaptureEnabled() && sckDisplayCaptureAvailable()",
		"q.captureWindow",
	)
	if !strings.Contains(darwinSCK, "SCScreenshotManager") ||
		!strings.Contains(darwinSCK, "captureImageWithFilter:configuration:completionHandler:") {
		t.Fatal("macOS native capture no longer proves ScreenCaptureKit/SCScreenshotManager acquisition")
	}

	x11ImageStart := strings.Index(linuxFast, "func (x *xClient) x11Image(")
	if x11ImageStart < 0 {
		t.Fatal("X11 native capture router missing")
	}
	assertPreferredBeforeFallback(
		t,
		"x11_fast_capture_linux.go",
		linuxFast[x11ImageStart:],
		"x.x11ShmImage",
		"xproto.GetImage",
	)
	if !strings.Contains(linuxFast, "shm.GetImage") || !strings.Contains(linuxCapture, "x.x11Image") {
		t.Fatal("Linux X11 native capture no longer proves MIT-SHM/XShm acquisition")
	}
}
