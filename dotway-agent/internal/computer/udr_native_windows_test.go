package computer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Spec011 capture fixture is a small borderless window that never takes
// focus, the keyboard or the mouse. The parent drives it over stdin with one
// byte per command and waits for "ok x y w h" after the change was composed.
//
//	DOTWAY_UDR_NATIVE=1 <binary> -test.v -test.run '^TestUDRNative'
//
// Long runs need DOTWAY_UDR_NATIVE_SOAK=1.
const (
	udrFixtureChildEnv = "DOTWAY_UDR_FIXTURE_CHILD"
	udrNativeEnv       = "DOTWAY_UDR_NATIVE"
	udrSoakEnv         = "DOTWAY_UDR_NATIVE_SOAK"
	udrWGCChildEnv     = "DOTWAY_UDR_WGC_CHILD"
	udrFramedEnv       = "DOTWAY_UDR_FIXTURE_FRAMED"
	udrFixtureWidth    = 240
	udrFixtureHeight   = 160
)

func init() {
	if os.Getenv(udrFixtureChildEnv) == "1" {
		runtime.LockOSThread()
		if err := udrFixtureMain(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

// Screen captures include the Windows color filter, which shifts saturated
// colors but keeps grays. 'G', 'M' and 'K' are therefore grays and identify a
// state on any host; 'C' is a saturated color for comparing routes.
var udrFixtureColors = map[byte]color.RGBA{
	'G': {R: 0x60, G: 0x60, B: 0x60, A: 0xff},
	'M': {R: 0xc8, G: 0xc8, B: 0xc8, A: 0xff},
	'K': {A: 0xff},
	'C': {R: 0x22, G: 0xc8, B: 0x21, A: 0xff},
}

var udrFixtureBrush uintptr

func udrFixtureProc(hwnd uintptr, message uint32, wparam, lparam uintptr) uintptr {
	const wmErase, wmMouseActivate, noActivate = 0x14, 0x21, 3
	switch message {
	case wmErase:
		var client winRect
		user32.NewProc("GetClientRect").Call(hwnd, uintptr(unsafe.Pointer(&client)))
		user32.NewProc("FillRect").Call(wparam, uintptr(unsafe.Pointer(&client)), udrFixtureBrush)
		return 1
	case wmMouseActivate:
		return noActivate
	}
	result, _, _ := user32.NewProc("DefWindowProcW").Call(hwnd, uintptr(message), wparam, lparam)
	return result
}

func udrFixtureMain() error {
	end, err := beginWindows(context.Background())
	if err != nil {
		return err
	}
	defer end()
	setBrush := func(c color.RGBA) {
		previous := udrFixtureBrush
		udrFixtureBrush, _, _ = gdi32.NewProc("CreateSolidBrush").Call(uintptr(c.R) | uintptr(c.G)<<8 | uintptr(c.B)<<16)
		if previous != 0 {
			deleteGDIObject.Call(previous)
		}
	}
	setBrush(udrFixtureColors['G'])
	name, _ := windows.UTF16PtrFromString("DotwayUDRFixture")
	instance, _, _ := kernel.NewProc("GetModuleHandleW").Call(0)
	class := fixtureWinClass{proc: windows.NewCallback(udrFixtureProc), instance: instance, name: name}
	class.size = uint32(unsafe.Sizeof(class))
	if id, _, err := user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&class))); id == 0 {
		return winError("RegisterClassExW", err)
	}
	var work winRect
	user32.NewProc("SystemParametersInfoW").Call(0x30, 0, uintptr(unsafe.Pointer(&work)), 0) // SPI_GETWORKAREA
	extended, style := uintptr(0x08000008), uintptr(0x80000000)                              // topmost without activation, popup
	if os.Getenv(udrFramedEnv) == "1" {
		// Windows Graphics Capture accepts application windows only.
		extended, style = extended|0x00040000, 0x00cf0000 // WS_EX_APPWINDOW, WS_OVERLAPPEDWINDOW
	}
	hwnd, _, err := createWindowW.Call(extended, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), style,
		uintptr(work.right-udrFixtureWidth-24), uintptr(work.bottom-udrFixtureHeight-24), udrFixtureWidth, udrFixtureHeight, 0, 0, instance, 0)
	if hwnd == 0 {
		return winError("CreateWindowExW", err)
	}
	defer destroyWindow.Call(hwnd)
	show := user32.NewProc("ShowWindow")
	show.Call(hwnd, 4) // SW_SHOWNOACTIVATE

	commands := make(chan byte)
	go func() {
		defer close(commands)
		in := bufio.NewReader(os.Stdin)
		for {
			b, err := in.ReadByte()
			if err != nil {
				return
			}
			commands <- b
		}
	}()
	pump := func() {
		var message fixtureWinMessage
		for {
			if ok, _, _ := user32.NewProc("PeekMessageW").Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0, 1); ok == 0 {
				return
			}
			user32.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&message)))
		}
	}
	settle := func() {
		pump()
		user32.NewProc("InvalidateRect").Call(hwnd, 0, 1)
		user32.NewProc("UpdateWindow").Call(hwnd)
		flushGDI.Call()
		pump()
		for i := 0; i < 3; i++ {
			captureDiagDwmFlush.Call()
		}
	}
	reply := func() {
		var bounds winRect
		windowRect.Call(hwnd, uintptr(unsafe.Pointer(&bounds)))
		r := bounds.image()
		fmt.Printf("ok %d %d %d %d\n", r.Min.X, r.Min.Y, r.Dx(), r.Dy())
	}
	settle()
	reply()
	affinity := user32.NewProc("SetWindowDisplayAffinity")
	for {
		select {
		case b, open := <-commands:
			if !open || b == 'Q' {
				return nil
			}
			switch b {
			case 'G', 'M', 'K', 'C':
				setBrush(udrFixtureColors[b])
			case 'P':
				affinity.Call(hwnd, 1)
			case 'X':
				affinity.Call(hwnd, 0x11)
			case 'N':
				affinity.Call(hwnd, 0)
			case 'H':
				show.Call(hwnd, 7) // SW_SHOWMINNOACTIVE
			case 'R':
				show.Call(hwnd, 4)
			case 'V':
				var at winRect
				windowRect.Call(hwnd, uintptr(unsafe.Pointer(&at)))
				const noSizeNoZOrderNoActivate = 0x15
				user32.NewProc("SetWindowPos").Call(hwnd, 0, uintptr(at.left-40), uintptr(at.top-30), 0, 0, noSizeNoZOrderNoActivate)
			}
			settle()
			reply()
		case <-time.After(10 * time.Millisecond):
			pump()
		}
	}
}

type udrFixture struct {
	t   testing.TB
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
	at  image.Rectangle
}

func requireUDRNative(t testing.TB) {
	t.Helper()
	if os.Getenv(udrNativeEnv) != "1" {
		t.Skip("set DOTWAY_UDR_NATIVE=1 on the authorized Windows fixture")
	}
	if err := checkCaptureReady(); err != nil {
		t.Fatal(err)
	}
}

func checkCaptureReady() error { return (winDesktop{}).CheckCaptureSession(context.Background()) }

func startUDRFixture(t testing.TB) *udrFixture {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), udrFixtureChildEnv+"=1")
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	f := &udrFixture{t: t, cmd: cmd, in: in, out: bufio.NewReader(out)}
	t.Cleanup(func() {
		_ = in.Close()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			t.Error("fixture needed forced termination")
		}
	})
	f.await()
	return f
}

func (f *udrFixture) await() {
	f.t.Helper()
	line, err := f.out.ReadString('\n')
	var x, y, w, h int
	if err == nil {
		_, err = fmt.Sscanf(strings.TrimSpace(line), "ok %d %d %d %d", &x, &y, &w, &h)
	}
	if err != nil {
		f.t.Fatalf("fixture reply %q: %v", line, err)
	}
	f.at = image.Rect(x, y, x+w, y+h)
}

func (f *udrFixture) send(command byte) {
	f.t.Helper()
	if _, err := f.in.Write([]byte{command}); err != nil {
		f.t.Fatal(err)
	}
	f.await()
}

func (f *udrFixture) layer() windowsScopeLayer {
	f.t.Helper()
	end, err := beginWindows(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	defer end()
	stack, err := windowsStack()
	if err != nil {
		f.t.Fatal(err)
	}
	for _, item := range stack {
		if item.window.PID == f.cmd.Process.Pid && windowsClassName(item.hwnd) == "DotwayUDRFixture" {
			return item
		}
	}
	f.t.Fatal("fixture window is not in the window stack")
	return windowsScopeLayer{}
}

// udrSolid reports the first pixel that differs from the expected color. The
// border is skipped: DWM may round or shade it.
func udrSolid(img image.Image, want color.RGBA) error {
	if img == nil {
		return errors.New("no image")
	}
	b := img.Bounds().Inset(12)
	for y := b.Min.Y; y < b.Max.Y; y += 7 {
		for x := b.Min.X; x < b.Max.X; x += 7 {
			got := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
			near := func(a, b uint8) bool { return max(a, b)-min(a, b) <= 3 }
			if !near(got.R, want.R) || !near(got.G, want.G) || !near(got.B, want.B) || got.A != 0xff {
				return fmt.Errorf("pixel (%d,%d) is %v, want %v", x, y, got, want)
			}
		}
	}
	return nil
}

func udrStats(samples []time.Duration) map[string]any {
	p50, p95, p99 := nativePercentiles3(samples)
	return map[string]any{"n": len(samples), "p50_us": p50.Microseconds(), "p95_us": p95.Microseconds(), "p99_us": p99.Microseconds()}
}

func setUDRGate(t testing.TB, dxgi, wgc bool) {
	t.Helper()
	value := map[bool]string{true: "1", false: "0"}
	for name, on := range map[string]bool{"DOTWAY_NATIVE_FIXTURE_DXGI_CAPTURE": dxgi, "DOTWAY_NATIVE_FIXTURE_WGC": wgc} {
		previous, had := os.LookupEnv(name)
		_ = os.Setenv(name, value[on])
		t.Cleanup(func() {
			if had {
				_ = os.Setenv(name, previous)
			} else {
				_ = os.Unsetenv(name)
			}
		})
	}
}

// T011-040: the same known-color fixture through every candidate.
func TestUDRNativeBackendBaseline(t *testing.T) {
	requireUDRNative(t)
	setUDRGate(t, true, false)
	t.Cleanup(resetDXGICaptureSessions)
	f := startUDRFixture(t)
	desktop := winDesktop{}
	ctx := t.Context()
	displays, err := desktop.Displays(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var display image.Rectangle
	for _, d := range displays {
		if f.at.In(d.Bounds.rectangle()) {
			display = d.Bounds.rectangle()
		}
	}
	crop := func(img image.Image) image.Image {
		return img.(*image.RGBA).SubImage(f.at.Sub(display.Min))
	}
	// SC-011-02 states its warm target for 1080p.
	fullHD := image.Rectangle{Min: display.Max.Sub(image.Pt(1920, 1080)), Max: display.Max}.Intersect(display)
	const warmups, samples = 5, 40
	for _, tc := range []struct {
		name    string
		changed bool
		capture func() (image.Image, string, error)
	}{
		{"gdi_region", true, func() (image.Image, string, error) {
			img, err := captureWindows(ctx, &f.at, true)
			return img, "gdi", err
		}},
		{"gdi_display", true, func() (image.Image, string, error) {
			img, err := captureWindows(ctx, &display, true)
			if err != nil {
				return nil, "", err
			}
			return crop(img), "gdi", nil
		}},
		{"gdi_1080p", true, func() (image.Image, string, error) {
			img, err := captureWindows(ctx, &fullHD, true)
			if err != nil {
				return nil, "", err
			}
			return img.(*image.RGBA).SubImage(f.at.Sub(fullHD.Min)), "gdi", nil
		}},
		{"dxgi_1080p_changed", true, func() (image.Image, string, error) {
			img, report, err := desktop.CaptureNativeReport(ctx, &fullHD)
			if err != nil {
				return nil, "", err
			}
			return img.(*image.RGBA).SubImage(f.at.Sub(fullHD.Min)), report.Backend + report.FallbackReason, nil
		}},
		{"dxgi_region_changed", true, func() (image.Image, string, error) {
			img, report, err := desktop.CaptureNativeReport(ctx, &f.at)
			return img, report.Backend + report.FallbackReason, err
		}},
		{"dxgi_region_unchanged", false, func() (image.Image, string, error) {
			img, report, err := desktop.CaptureNativeReport(ctx, &f.at)
			return img, report.Backend + report.FallbackReason, err
		}},
		{"dxgi_display_changed", true, func() (image.Image, string, error) {
			img, report, err := desktop.CaptureNativeReport(ctx, &display)
			if err != nil {
				return nil, "", err
			}
			return crop(img), report.Backend + report.FallbackReason, nil
		}},
		{"dxgi_display_cold", true, func() (image.Image, string, error) {
			resetDXGICaptureSessions()
			img, report, err := desktop.CaptureNativeReport(ctx, &display)
			if err != nil {
				return nil, "", err
			}
			return crop(img), report.Backend + report.FallbackReason, nil
		}},
		{"printwindow_window", true, func() (image.Image, string, error) {
			item := f.layer()
			end, err := beginWindows(ctx)
			if err != nil {
				return nil, "", err
			}
			defer end()
			img, err := printScopedWindow(item, f.at)
			return img, "printwindow", err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			times := make([]time.Duration, 0, samples)
			routes := map[string]int{}
			wrong := 0
			colors := []byte{'G', 'M'}
			current := byte('G')
			f.send(current)
			for i := 0; i < warmups+samples; i++ {
				if tc.changed {
					current = colors[i%2]
					f.send(current)
				}
				started := time.Now()
				img, route, err := tc.capture()
				elapsed := time.Since(started)
				if err != nil {
					t.Fatalf("sample %d: %v", i, err)
				}
				if err := udrSolid(img, udrFixtureColors[current]); err != nil {
					wrong++
					t.Errorf("sample %d (%s): %v", i, route, err)
				}
				if i >= warmups {
					times = append(times, elapsed)
					routes[route]++
				}
			}
			fields := udrStats(times)
			fields["backend"], fields["routes"], fields["wrong_frames"] = tc.name, routes, wrong
			fields["display"], fields["fixture"] = BoundsOf(display), BoundsOf(f.at)
			evidence(t, "backend_baseline", fields)
		})
	}
}

// T011-042/043: a capture must show the state that was composed before it,
// also right after a canceled request and whichever route served it.
func TestUDRNativeFreshness(t *testing.T) {
	requireUDRNative(t)
	setUDRGate(t, true, false)
	t.Cleanup(resetDXGICaptureSessions)
	f := startUDRFixture(t)
	desktop := winDesktop{}
	const freshnessCaptures = 600
	random := rand.New(rand.NewSource(11))
	routes, canceled, stale := map[string]int{}, 0, 0
	keys := []byte{'G', 'M', 'K'}
	for i := 0; i < freshnessCaptures; i++ {
		key := keys[random.Intn(len(keys))]
		f.send(key)
		if i%3 == 0 {
			ctx, cancel := context.WithCancel(t.Context())
			timer := time.AfterFunc(time.Duration(random.Intn(4000))*time.Microsecond, cancel)
			if _, _, err := desktop.CaptureNativeReport(ctx, &f.at); errors.Is(err, context.Canceled) {
				canceled++
			}
			timer.Stop()
			cancel()
		}
		img, report, err := desktop.CaptureNativeReport(t.Context(), &f.at)
		if err != nil {
			t.Fatalf("capture %d: %v", i, err)
		}
		routes[report.Backend+report.FallbackReason]++
		if err := udrSolid(img, udrFixtureColors[key]); err != nil {
			stale++
			t.Errorf("capture %d via %+v shows another state: %v", i, report, err)
		}
	}
	end, err := beginWindows(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	output, err := findDXGIOutputForRegion(f.at)
	if err != nil {
		t.Fatal(err)
	}
	defer output.adapter.release()
	defer output.output.release()
	evidence(t, "freshness", map[string]any{
		"output": BoundsOf(output.desc.DesktopCoordinates.image()), "output_rotation": output.desc.Rotation,
		"captures": freshnessCaptures, "stale": stale, "canceled_first": canceled, "routes": routes})
}

// T011-047: protected content is a typed failure on every route and on every
// repetition; a legitimately black window is an ordinary image.
func TestUDRNativeProtectedAndBlack(t *testing.T) {
	requireUDRNative(t)
	setUDRGate(t, true, false)
	t.Cleanup(resetDXGICaptureSessions)
	f := startUDRFixture(t)
	desktop := winDesktop{}
	ctx := t.Context()

	f.send('K')
	img, report, err := desktop.CaptureNativeReport(ctx, &f.at)
	if err != nil {
		t.Fatalf("legitimate black: %v", err)
	}
	if err := udrSolid(img, udrFixtureColors['K']); err != nil {
		t.Fatal(err)
	}
	evidence(t, "legitimate_black", map[string]any{"route": report, "accepted": true})

	f.send('G')
	f.send('P')
	refused := 0
	for i := 0; i < 20; i++ {
		img, report, err := desktop.CaptureNativeReport(ctx, &f.at)
		if !errors.Is(err, ErrProtectedSurface) || img != nil {
			t.Fatalf("protected window, attempt %d via %+v: image=%v err=%v", i, report, img != nil, err)
		}
		refused++
	}
	protected, err := desktop.WindowCaptureProtected(ctx, f.layer().window)
	if err != nil || !protected {
		t.Fatalf("protected window not recognized: %v %v", protected, err)
	}
	f.send('N')
	f.send('M')
	img, report, err = desktop.CaptureNativeReport(ctx, &f.at)
	if err != nil {
		t.Fatalf("capture after protection was removed: %v", err)
	}
	if err := udrSolid(img, udrFixtureColors['M']); err != nil {
		t.Fatal(err)
	}
	evidence(t, "protected_content", map[string]any{"attempts": refused, "images_returned": 0, "recovered_via": report})
}

// T011-045: exact-window capture is bound to the native window identity.
func TestUDRNativeExactWindow(t *testing.T) {
	requireUDRNative(t)
	setUDRGate(t, false, false)
	f := startUDRFixture(t)
	desktop := winDesktop{}
	ctx := t.Context()
	owner := f.layer().window
	allow := func(w Window) bool { return w.WindowID == owner.WindowID && w.ScopeID == owner.ScopeID }
	at := f.at
	img, err := desktop.CaptureScoped(ctx, at, allow)
	if err != nil {
		t.Fatal(err)
	}
	if err := udrSolid(img, udrFixtureColors['G']); err != nil {
		t.Fatal(err)
	}

	// A larger region shows the approved window only; everything else is black.
	around := at.Inset(-20)
	img, err = desktop.CaptureScoped(ctx, around, allow)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []image.Point{{3, 3}, {around.Dx() - 4, 3}, {3, around.Dy() - 4}, {around.Dx() - 4, around.Dy() - 4}} {
		if got := color.RGBAModel.Convert(img.At(p.X, p.Y)).(color.RGBA); got != (color.RGBA{A: 0xff}) {
			t.Fatalf("foreign pixel %v at %v is visible in a window-scoped capture", got, p)
		}
	}
	// No approval: no pixels, even though the window is on screen.
	img, err = desktop.CaptureScoped(ctx, at, func(Window) bool { return false })
	if err == nil && udrSolid(img, udrFixtureColors['K']) != nil {
		t.Fatal("unapproved window is visible")
	}

	f.send('H')
	img, err = desktop.CaptureScoped(ctx, at, allow)
	minimized := "error"
	if err == nil {
		minimized = "masked"
		if udrSolid(img, udrFixtureColors['K']) != nil {
			t.Fatal("minimized window returned foreground content")
		}
	}
	f.send('R')
	f.send('V')
	if f.at == at {
		t.Fatal("fixture did not move")
	}
	if _, err := desktop.CaptureScoped(ctx, f.at, allow); err != nil {
		t.Fatalf("moved window: %v", err)
	}
	evidence(t, "exact_window", map[string]any{
		"foreign_pixels": 0, "unapproved_pixels": 0, "minimized": minimized, "moved": true,
	})
}

// T011-046: WGC runs in a child process because an access violation cannot be
// recovered. Fresh goroutines keep their stacks small, so that calls into the
// native API happen while the Go stack still grows.
func TestUDRNativeWGCContainment(t *testing.T) {
	requireUDRNative(t)
	if os.Getenv(udrWGCChildEnv) != "" {
		t.Skip("child role")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	loops := 200
	if raw, err := strconv.Atoi(os.Getenv("DOTWAY_UDR_WGC_LOOPS")); err == nil && raw > 0 {
		loops = raw
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.v", "-test.run=^TestUDRNativeWGCLoop$", "-test.timeout=4m")
	cmd.Env = append(os.Environ(), udrWGCChildEnv+"="+strconv.Itoa(loops))
	out, runErr := cmd.CombinedOutput()
	code := cmd.ProcessState.ExitCode()
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.Contains(line, "DOTWAY_NATIVE_EVIDENCE") || strings.Contains(line, "Error") || strings.Contains(line, "Exception") || strings.Contains(line, "FAIL") {
			t.Log(strings.TrimSpace(line))
		}
	}
	evidence(t, "wgc_containment", map[string]any{"loops": loops, "exit_code": code, "parent_alive": true, "crashed": uint32(code) == 0xc0000005})
	if runErr != nil {
		t.Errorf("WGC child failed: %v", runErr)
	}
}

func TestUDRNativeWGCLoop(t *testing.T) {
	loops, err := strconv.Atoi(os.Getenv(udrWGCChildEnv))
	if err != nil {
		t.Skip("runs as a child of TestUDRNativeWGCContainment")
	}
	requireUDRNative(t)
	setUDRGate(t, false, true)
	t.Setenv(udrFramedEnv, "1")
	f := startUDRFixture(t)
	times := make([]time.Duration, 0, loops)
	wrong, failed := 0, map[string]int{}
	for i := 0; i < loops; i++ {
		key := []byte{'G', 'M'}[i%2]
		f.send(key)
		item := f.layer()
		type result struct {
			img     image.Image
			err     error
			elapsed time.Duration
		}
		done := make(chan result)
		go func() {
			end, err := beginWindows(t.Context())
			if err != nil {
				done <- result{err: err}
				return
			}
			defer end()
			started := time.Now()
			img, err := captureScopedWindowWGC(t.Context(), item, f.at)
			done <- result{img, err, time.Since(started)}
		}()
		r := <-done
		if r.err != nil {
			failed[r.err.Error()]++
			continue
		}
		times = append(times, r.elapsed)
		client := r.img.(*image.RGBA).SubImage(r.img.Bounds().Inset(45))
		if err := udrSolid(client, udrFixtureColors[key]); err != nil {
			wrong++
			if wrong == 1 {
				t.Log(err)
			}
		}
	}
	fields := udrStats(append(times, 0)[:max(len(times), 1)])
	fields["loops"], fields["wrong_frames"], fields["errors"] = loops, wrong, failed
	evidence(t, "wgc_window", fields)
	if wrong != 0 || len(failed) != 0 {
		t.Fail()
	}
}

type udrProcessMemory struct {
	size, faults                                           uint32
	peakWorking, working                                   uintptr
	quotaPeakPaged, quotaPaged, quotaPeakNonPaged, quotaNP uintptr
	pagefile, peakPagefile, private                        uintptr
}

func udrResources(t testing.TB) map[string]uint64 {
	t.Helper()
	runtime.GC()
	process, _, _ := kernel.NewProc("GetCurrentProcess").Call()
	memory := udrProcessMemory{}
	memory.size = uint32(unsafe.Sizeof(memory))
	kernel.NewProc("K32GetProcessMemoryInfo").Call(process, uintptr(unsafe.Pointer(&memory)), uintptr(memory.size))
	var handles uint32
	kernel.NewProc("GetProcessHandleCount").Call(process, uintptr(unsafe.Pointer(&handles)))
	gdi, _, _ := user32.NewProc("GetGuiResources").Call(process, 0)
	return map[string]uint64{"handles": uint64(handles), "gdi_objects": uint64(gdi), "private_kb": uint64(memory.private) >> 10, "working_kb": uint64(memory.working) >> 10}
}

// T011-049/084/086: 10,000 captures of the known-color fixture.
func TestUDRNativeSoak(t *testing.T) {
	requireUDRNative(t)
	if os.Getenv(udrSoakEnv) != "1" {
		t.Skip("set DOTWAY_UDR_NATIVE_SOAK=1 for the 10,000-call run")
	}
	setUDRGate(t, true, false)
	t.Cleanup(resetDXGICaptureSessions)
	f := startUDRFixture(t)
	desktop := winDesktop{}
	key := byte('G')
	capture := func(i int) (string, error) {
		if i%20 == 0 {
			key = map[byte]byte{'G': 'M', 'M': 'G'}[key]
			f.send(key)
		}
		img, report, err := desktop.CaptureNativeReport(t.Context(), &f.at)
		if err != nil {
			return "", err
		}
		return report.Backend + report.FallbackReason, udrSolid(img, udrFixtureColors[key])
	}
	for i := 0; i < 200; i++ {
		if _, err := capture(i); err != nil {
			t.Fatalf("warmup %d: %v", i, err)
		}
	}
	const calls = 10000
	warm := udrResources(t)
	checkpoints := []map[string]uint64{}
	routes, failures := map[string]int{}, 0
	times := make([]time.Duration, 0, calls)
	started := time.Now()
	for i := 0; i < calls; i++ {
		at := time.Now()
		route, err := capture(i)
		if i%20 != 0 {
			times = append(times, time.Since(at))
		}
		if err != nil {
			failures++
			t.Errorf("call %d via %s: %v", i, route, err)
			if failures > 10 {
				t.FailNow()
			}
		}
		routes[route]++
		if (i+1)%2500 == 0 {
			checkpoints = append(checkpoints, udrResources(t))
		}
	}
	elapsed := time.Since(started)
	after := udrResources(t)
	time.Sleep(2*dxgiSessionIdle + time.Second)
	idle, open := udrResources(t), openDXGISessionCount()
	fields := udrStats(times)
	fields["calls"], fields["failures"], fields["routes"], fields["total_ms"] = calls, failures, routes, elapsed.Milliseconds()
	fields["warm"], fields["checkpoints"], fields["after"], fields["idle"] = warm, checkpoints, after, idle
	fields["open_sessions_after_idle"] = open
	evidence(t, "capture_soak", fields)
	if after["handles"] > warm["handles"]+16 || after["gdi_objects"] > warm["gdi_objects"]+4 || after["private_kb"] > warm["private_kb"]+32<<10 {
		t.Errorf("resources grew: warm=%v after=%v", warm, after)
	}
	if open != 0 {
		t.Errorf("%d duplication sessions stayed open while idle", open)
	}
}

// T011-043: both routes return the same pixels for the same desktop state, so
// the compatibility route is equivalent for the same region.
func TestUDRNativeRoutesAreEquivalent(t *testing.T) {
	requireUDRNative(t)
	setUDRGate(t, true, false)
	t.Cleanup(resetDXGICaptureSessions)
	f := startUDRFixture(t)
	compared, worst := 0, 0
	for i := 0; i < 40; i++ {
		f.send([]byte{'C', 'M', 'K', 'G'}[i%4])
		img, report, err := (winDesktop{}).CaptureNativeReport(t.Context(), &f.at)
		if err != nil {
			t.Fatal(err)
		}
		if report.Backend != "dxgi_desktop_duplication" {
			continue
		}
		gdi, err := captureWindows(t.Context(), &f.at, true)
		if err != nil {
			t.Fatal(err)
		}
		compared++
		a, b := img.(*image.RGBA), gdi.(*image.RGBA)
		if a.Bounds() != b.Bounds() {
			t.Fatalf("geometry differs: %v %v", a.Bounds(), b.Bounds())
		}
		for j := range a.Pix {
			worst = max(worst, int(max(a.Pix[j], b.Pix[j])-min(a.Pix[j], b.Pix[j])))
		}
	}
	evidence(t, "route_equivalence", map[string]any{"compared": compared, "worst_channel_difference": worst})
	if compared == 0 || worst > 2 {
		t.Fatalf("compared=%d worst channel difference=%d", compared, worst)
	}
}
