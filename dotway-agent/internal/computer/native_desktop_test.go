//go:build windows || darwin

package computer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

const (
	fixtureChild  = "DOTWAY_NATIVE_FIXTURE_CHILD"
	fixtureMode   = "DOTWAY_NATIVE_FIXTURE_MODE"
	fixtureScript = "dotway-ñ-中"
)

type nativeEvent struct {
	Kind   string
	Window Bounds
	Region Bounds
	Point  image.Point
}

func init() {
	if os.Getenv(fixtureChild) != "" {
		runtime.LockOSThread()
	}
}

func TestMain(m *testing.M) {
	if title := os.Getenv(fixtureChild); title != "" {
		if os.Getenv(fixtureMode) != "consented" {
			fmt.Fprintln(os.Stderr, "fixture child requires explicit consented mode")
			os.Exit(2)
		}
		if _, _, err := nativeFixturePreflight(context.Background(), "consented"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		stop := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			close(stop)
		}()
		enc := json.NewEncoder(os.Stdout)
		if err := runNativeWindow(title, stop, enc.Encode); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type nativeChildProcess struct {
	events  chan nativeEvent
	stopped chan struct{}
	done    chan struct{}
	input   io.WriteCloser
	cmd     *exec.Cmd
	mu      sync.Mutex
	result  error
}

func startNativeChild(t *testing.T, title string) *nativeChildProcess {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal("cannot locate fixture executable")
	}
	cmd := exec.Command(self, "-test.run=^$")
	cmd.Env = append(os.Environ(), fixtureChild+"="+title)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal("cannot open fixture event pipe")
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		_ = out.Close()
		t.Fatal("cannot open fixture stop pipe")
	}
	if err := cmd.Start(); err != nil {
		_ = out.Close()
		_ = input.Close()
		t.Fatal("fixture child could not start")
	}
	child := &nativeChildProcess{events: make(chan nativeEvent, 64), stopped: make(chan struct{}), done: make(chan struct{}), input: input, cmd: cmd}
	t.Cleanup(func() { child.close(t) })
	go func() {
		defer close(child.done)
		defer close(child.events)
		defer out.Close()
		dec := json.NewDecoder(out)
		for {
			var event nativeEvent
			if err := dec.Decode(&event); err != nil {
				if !errors.Is(err, io.EOF) {
					_ = cmd.Process.Kill()
				}
				break
			}
			select {
			case child.events <- event:
			case <-child.stopped:
			}
		}
		err := cmd.Wait()
		child.mu.Lock()
		child.result = err
		child.mu.Unlock()
	}()
	return child
}

func (child *nativeChildProcess) close(t *testing.T) {
	t.Helper()
	select {
	case <-child.stopped:
		return
	default:
		close(child.stopped)
	}
	_ = child.input.Close()
	select {
	case <-child.done:
		child.mu.Lock()
		err := child.result
		child.mu.Unlock()
		if err != nil {
			t.Error("fixture child did not exit cleanly")
		}
	case <-time.After(3 * time.Second):
		_ = child.cmd.Process.Kill()
		<-child.done
		t.Error("fixture child needed forced termination")
	}
}

func (child *nativeChildProcess) next(t *testing.T, kind string) nativeEvent {
	t.Helper()
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			t.Fatalf("fixture did not report %s", kind)
		case event, ok := <-child.events:
			if !ok {
				t.Fatalf("fixture exited while waiting for %s", kind)
			}
			if event.Kind == "extra_input" {
				t.Fatal("fixture received unexpected input")
			}
			if event.Kind == kind {
				return event
			}
		}
	}
}

func (b Bounds) rectangle() image.Rectangle {
	return image.Rect(b.X, b.Y, b.X+b.Width, b.Y+b.Height)
}

func waitNativeForeground(t *testing.T, backend Backend, title string, expected Bounds) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	activated := false
	for {
		w, err := backend.ActiveWindow(ctx)
		if err == nil && w.Title != title && !activated {
			// Windows' foreground lock refuses the child's own
			// SetForegroundWindow when the runner is not in front. Use the
			// production activation path on the fixture executable only.
			activated = true
			if apps, ok := backend.(AppController); ok {
				_, _ = apps.Activate(ctx, AppTarget{App: filepath.Base(os.Args[0])})
			}
			continue
		}
		if err == nil && w.Title == title {
			if w.Bounds != expected {
				t.Fatal("foreground bounds differed from native fixture geometry")
			}
			return
		}
		if wait(ctx, 30*time.Millisecond) != nil {
			t.Fatal("synthetic fixture could not acquire foreground; no input sent")
		}
	}
}

func checkFixtureForeground(t *testing.T, backend Backend, title string, geometry Bounds) {
	t.Helper()
	if err := nativeConsent(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if err := verifyFixtureForeground(t.Context(), title, geometry, backend.ActiveWindow); err != nil {
		t.Fatal(err)
	}
}

func checkFixtureColor(t *testing.T, im image.Image, point image.Point) {
	t.Helper()
	if !point.In(im.Bounds()) {
		t.Fatal("fixture point is outside returned image")
	}
	r, g, b, a := im.At(point.X, point.Y).RGBA()
	if a < 0xf000 || g < 0x7000 || g < r+0x4000 || g < b+0x4000 {
		t.Fatal("capture did not contain the synthetic window's green color patch")
	}
}

func evidence(t *testing.T, name string, fields map[string]any) {
	t.Helper()
	fields["case"] = name
	line, err := json.Marshal(fields)
	if err != nil {
		t.Fatal("cannot encode evidence")
	}
	t.Log("DOTWAY_NATIVE_EVIDENCE " + string(line))
}

func nativeFixturePreflight(ctx context.Context, mode string) (string, string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", "", errors.New("cannot identify fixture executable")
	}
	cfg := fixtureRunConfig{mode: mode, lease: os.Getenv("DOTWAY_NATIVE_LEASE"), expectedSHA: os.Getenv(fixtureHashEnv)}
	digest, err := cfg.preflight(ctx, self, verifyNativeIdentity, nativeConsent)
	return self, digest, err
}

func TestNativeDesktopFixture(t *testing.T) {
	mode := os.Getenv(fixtureMode)
	if mode == "" {
		t.Skip("native fixture requires an explicit mode and a D-issued machine lease")
	}
	self, digest, err := nativeFixturePreflight(t.Context(), mode)
	if err != nil {
		t.Fatal(err)
	}
	evidence(t, "preflight", map[string]any{
		"goos": runtime.GOOS, "goarch": runtime.GOARCH, "go": runtime.Version(), "mode": mode,
		"sha256": digest, "fixture": filepath.Base(self),
		"lease": os.Getenv("DOTWAY_NATIVE_LEASE"),
	})

	if mode == "denied" {
		evidence(t, "native_permission_denied", map[string]any{"result": "verified", "gui_opened": false})
		return
	}

	title := fmt.Sprintf("Dotway native fixture %d", os.Getpid())
	child := startNativeChild(t, title)
	ready := child.next(t, "ready")
	desktop := New()
	ctx := t.Context()

	t.Run("displays_and_window_bounds", func(t *testing.T) {
		displays, err := desktop.Displays(ctx)
		if err != nil || len(displays) != 1 {
			t.Fatal("fixture requires one active display in the isolated desktop")
		}
		display := displays[0]
		if !display.Primary || !ready.Window.rectangle().In(display.Bounds.rectangle()) ||
			ready.Window.Width < 160 || ready.Window.Height < 120 ||
			!ready.Region.rectangle().In(ready.Window.rectangle()) ||
			!ready.Point.In(ready.Window.rectangle()) {
			t.Fatal("synthetic fixture geometry is outside expected primary display")
		}
		waitNativeForeground(t, desktop, title, ready.Window)
		evidence(t, "displays_and_window_bounds", map[string]any{"display": display.Bounds, "window": ready.Window})
	})
	if t.Failed() {
		return
	}

	t.Run("capture_and_region", func(t *testing.T) {
		displays, err := desktop.Displays(ctx)
		if err != nil || len(displays) != 1 {
			t.Fatal("display changed during fixture")
		}
		bounds := displays[0].Bounds.rectangle()
		checkFixtureForeground(t, desktop, title, ready.Window)
		start := time.Now()
		full, err := desktop.Capture(ctx, nil)
		fullTime := time.Since(start)
		w, h := CaptureSize(bounds)
		if err != nil || full == nil || full.Bounds().Size() != image.Pt(w, h) {
			t.Fatal("full capture failed or dimensions differed from expected scaling")
		}
		region := ready.Region.rectangle()
		x := region.Min.X + region.Dx()/2 - bounds.Min.X
		y := region.Min.Y + region.Dy()/2 - bounds.Min.Y
		checkFixtureColor(t, full, full.Bounds().Min.Add(image.Pt(x*w/bounds.Dx(), y*h/bounds.Dy())))
		checkFixtureForeground(t, desktop, title, ready.Window)
		start = time.Now()
		patch, err := desktop.Capture(ctx, &region)
		regionTime := time.Since(start)
		if err != nil || patch == nil || patch.Bounds().Size() != region.Size() {
			t.Fatal("region capture failed or dimensions differed from expected size")
		}
		checkFixtureColor(t, patch, patch.Bounds().Min.Add(image.Pt(region.Dx()/2, region.Dy()/2)))
		outside := image.Rect(bounds.Min.X-1, bounds.Min.Y, bounds.Min.X+5, bounds.Min.Y+6)
		checkFixtureForeground(t, desktop, title, ready.Window)
		if _, err := desktop.Capture(ctx, &outside); err == nil {
			t.Fatal("out-of-bounds capture was accepted")
		}
		evidence(t, "capture_and_region", map[string]any{"full_us": fullTime.Microseconds(), "region_us": regionTime.Microseconds(), "region": ready.Region})
	})
	if t.Failed() {
		return
	}

	t.Run("clipboard", func(t *testing.T) {
		checkFixtureForeground(t, desktop, title, ready.Window)
		empty, err := nativeClipboardEmpty(ctx)
		if err != nil || !empty {
			t.Fatal("fixture requires an empty clipboard; clipboard was left unchanged")
		}
		value := "Dotway fixture clipboard ñ 中"
		checkFixtureForeground(t, desktop, title, ready.Window)
		if err := desktop.WriteClipboard(ctx, value); err != nil {
			t.Fatal("synthetic clipboard write failed")
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := nativeClearClipboard(ctx, value); err != nil {
				t.Error("fixture could not clear its synthetic clipboard text")
				return
			}
			if empty, err := nativeClipboardEmpty(ctx); err != nil || !empty {
				t.Error("fixture clipboard teardown could not be verified")
			}
		})
		checkFixtureForeground(t, desktop, title, ready.Window)
		if text, err := desktop.ReadClipboard(ctx); err != nil || text != value {
			t.Fatal("synthetic clipboard readback differed")
		}
		evidence(t, "clipboard", map[string]any{"unicode_roundtrip": true})
	})
	if t.Failed() {
		return
	}

	t.Run("click_and_unicode_type", func(t *testing.T) {
		checkFixtureForeground(t, desktop, title, ready.Window)
		if err := desktop.Click(ctx, ready.Point, "left", false); err != nil {
			t.Fatal("fixture click failed")
		}
		child.next(t, "click")
		checkFixtureForeground(t, desktop, title, ready.Window)
		if err := desktop.Type(ctx, fixtureScript, 5*time.Millisecond); err != nil {
			t.Fatal("fixture Unicode type failed")
		}
		child.next(t, "typed")
		evidence(t, "click_and_unicode_type", map[string]any{"click_observed": true, "unicode_observed": true})
	})
	if t.Failed() {
		return
	}

	t.Run("cancellation", func(t *testing.T) {
		checkFixtureForeground(t, desktop, title, ready.Window)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		region := ready.Region.rectangle()
		for name, call := range map[string]func() error{
			"capture":   func() error { _, err := desktop.Capture(cancelled, &region); return err },
			"click":     func() error { return desktop.Click(cancelled, ready.Point, "left", false) },
			"type":      func() error { return desktop.Type(cancelled, "unexpected", 0) },
			"clipboard": func() error { return desktop.WriteClipboard(cancelled, "unexpected") },
		} {
			if err := call(); !errors.Is(err, context.Canceled) {
				t.Fatalf("%s did not honor a canceled context", name)
			}
		}
		checkFixtureForeground(t, desktop, title, ready.Window)
		if empty, err := nativeClipboardEmpty(ctx); err != nil || !empty {
			t.Fatal("canceled clipboard operation changed the fixture clipboard")
		}
		select {
		case <-child.events:
			t.Fatal("fixture received input or exited during cancellation check")
		case <-time.After(150 * time.Millisecond):
		}
		inFlight, stop := context.WithCancel(ctx)
		defer stop()
		typed := make(chan error, 1)
		go func() {
			if err := nativeConsent(inFlight, true); err != nil {
				typed <- err
				return
			}
			if err := verifyFixtureForeground(inFlight, title, ready.Window, desktop.ActiveWindow); err != nil {
				typed <- err
				return
			}
			typed <- desktop.Type(inFlight, "!unexpected", 2*time.Second)
		}()
		child.next(t, "cancel_started")
		stop()
		select {
		case err := <-typed:
			if !errors.Is(err, context.Canceled) {
				t.Fatal("in-flight type did not return cancellation")
			}
		case <-time.After(time.Second):
			t.Fatal("in-flight type did not stop promptly")
		}
		select {
		case <-child.events:
			t.Fatal("fixture received additional input after in-flight cancellation")
		case <-time.After(150 * time.Millisecond):
		}
		evidence(t, "cancellation", map[string]any{"pre_cancelled_native_calls": 4, "in_flight_type_cancelled": true})
	})

	t.Run("cleanup", func(t *testing.T) {
		child.close(t)
		if w, err := desktop.ActiveWindow(ctx); err == nil && w.Title == title {
			t.Fatal("fixture window remained foreground after child exit")
		}
		if !t.Failed() {
			evidence(t, "cleanup", map[string]any{"fixture_process_exited": true, "fixture_window_closed": true})
		}
	})
}
