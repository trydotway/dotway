package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

type desktopFixture struct {
	captures     int
	clipboard    string
	available    bool
	captureImage image.Image
	consentCheck func()
}

func (f *desktopFixture) CheckCaptureSession(context.Context) error {
	if f.consentCheck != nil {
		f.consentCheck()
	}
	if !f.available {
		return computer.ErrUnavailable
	}
	return nil
}
func (f *desktopFixture) Capture(_ context.Context, region *image.Rectangle) (image.Image, error) {
	f.captures++
	if f.captureImage != nil {
		return f.captureImage, nil
	}
	if region == nil {
		return image.NewRGBA(image.Rect(0, 0, 30, 20)), nil
	}
	return image.NewRGBA(image.Rect(0, 0, region.Dx(), region.Dy())), nil
}
func (*desktopFixture) ActiveWindow(context.Context) (computer.Window, error) {
	return computer.Window{Title: "fixture"}, nil
}
func (*desktopFixture) Displays(context.Context) ([]computer.Display, error)   { return nil, nil }
func (*desktopFixture) Click(context.Context, image.Point, string, bool) error { return nil }
func (*desktopFixture) Type(context.Context, string, time.Duration) error      { return nil }
func (f *desktopFixture) ReadClipboard(context.Context) (string, error)        { return f.clipboard, nil }
func (f *desktopFixture) WriteClipboard(_ context.Context, text string) error {
	f.clipboard = text
	return nil
}

func visionFixtureRegistry(t *testing.T, fixture *desktopFixture) *engine.Registry {
	t.Helper()
	r, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err := registerVisionBackend(r, fixture); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDesktopAuditAndContract(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses an isolated Linux policy configuration")
	}
	if os.Getenv("DOTWAY_TEST_DESKTOP_AUDIT_CHILD") != "1" {
		c := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDesktopAuditAndContract$")
		c.Env = append(os.Environ(), "DOTWAY_TEST_DESKTOP_AUDIT_CHILD=1", "XDG_CONFIG_HOME="+t.TempDir())
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("isolated desktop policy test: %v\n%s", err, out)
		}
		return
	}
	f := &desktopFixture{available: true}
	// Without the Gateway's device-level Computer Use grant nothing runs.
	disabled := visionFixtureRegistry(t, f)
	ungranted := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "fixture-a", DeviceID: "synthetic-device"})
	if _, err := disabled.Call(ungranted, "screen.capture", nil); !errors.Is(err, computer.ErrComputerUseDisabled) || f.captures != 0 {
		t.Fatalf("unconsented capture executed: count=%d err=%v", f.captures, err)
	}
	if _, err := disabled.Call(t.Context(), "screen.capture", nil); !errors.Is(err, computer.ErrComputerUseDisabled) || f.captures != 0 {
		t.Fatalf("local call without a Gateway grant executed: count=%d err=%v", f.captures, err)
	}
	if _, err := disabled.Call(ungranted, "desktop.read_clipboard", nil); err == nil {
		t.Fatal("clipboard extension exposed without the device grant")
	}
	if got, err := disabled.Call(ungranted, "desktop.capabilities", nil); err != nil || got.(map[string]any)["structuredContent"].(map[string]any)["code"] != "COMPUTER_USE_DISABLED" {
		t.Fatalf("capabilities without grant = %v, %v", got, err)
	}

	r := visionFixtureRegistry(t, f)
	a := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "fixture-a", DeviceID: "synthetic-device", ComputerUse: true})
	b := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "fixture-b", DeviceID: "synthetic-device", ComputerUse: true})
	call := func(ctx context.Context, name string, args map[string]any) map[string]any {
		t.Helper()
		got, err := r.Call(ctx, name, args)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return got.(map[string]any)
	}

	anonymous := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{DeviceID: "synthetic-device", Actor: "  ", ComputerUse: true})
	if _, err := r.Call(anonymous, "screen.capture", nil); err == nil || f.captures != 0 {
		t.Fatalf("desktop capture accepted without authenticated actor: %v", err)
	}

	region := call(a, "screen.capture_region", map[string]any{"x": -2, "y": 3, "width": 9, "height": 7})
	entry := region["content"].([]any)[0].(map[string]any)
	raw, err := base64.StdEncoding.DecodeString(entry["data"].(string))
	if err != nil || entry["mimeType"] != "image/png" {
		t.Fatalf("invalid image content: %v", err)
	}
	im, err := png.Decode(bytes.NewReader(raw))
	if err != nil || im.Bounds().Size() != image.Pt(9, 7) {
		t.Fatalf("invalid capture size or format: %v", err)
	}

	f.captureImage = image.NewRGBA(image.Rect(0, 0, 800, 400))
	optimized := call(a, "screen.capture_region", map[string]any{
		"x": 10, "y": 20, "width": 800, "height": 400, "format": "jpeg", "max_edge": 200,
	})
	optimizedEntry := optimized["content"].([]any)[0].(map[string]any)
	optimizedRaw, err := base64.StdEncoding.DecodeString(optimizedEntry["data"].(string))
	if err != nil || optimizedEntry["mimeType"] != "image/jpeg" {
		t.Fatalf("invalid optimized image content: %v", err)
	}
	optimizedImage, err := jpeg.Decode(bytes.NewReader(optimizedRaw))
	if err != nil || optimizedImage.Bounds().Size() != image.Pt(200, 100) {
		t.Fatalf("optimized capture size or format: %v", err)
	}
	optimizedMeta := optimized["structuredContent"].(map[string]any)
	space := optimizedMeta["coordinate_space"].(map[string]any)
	if optimizedMeta["mime"] != "image/jpeg" || optimizedMeta["bytes"] != len(optimizedRaw) ||
		optimizedMeta["image_width"] != 200 || optimizedMeta["image_height"] != 100 ||
		space["scale_x"] != float64(4) || space["scale_y"] != float64(4) {
		t.Fatalf("optimized capture metadata: %v", optimizedMeta)
	}
	if _, err := r.Call(a, "screen.capture_region", map[string]any{"x": 0, "y": 0, "width": 10, "height": 10, "format": "webp"}); err == nil {
		t.Fatal("unsupported region capture format accepted")
	}
	if _, err := r.Call(a, "screen.capture_region", map[string]any{"x": 0, "y": 0, "width": 10, "height": 10, "max_edge": 64}); err == nil {
		t.Fatal("out-of-range region capture max_edge accepted")
	}

	f.captureImage = nil
	sample := func(ctx context.Context) string {
		return call(ctx, "screen.get_latest", nil)["structuredContent"].(map[string]any)["source"].(string)
	}
	if sample(a) != "fresh" || sample(a) != "cache" || sample(b) != "fresh" {
		t.Fatal("desktop frame escaped its actor scope")
	}
	f.available = false
	if _, err := r.Call(b, "screen.get_latest", nil); !errors.Is(err, computer.ErrUnavailable) {
		t.Fatalf("cached screenshot accessible after native loss: %v", err)
	}
	if _, err := r.Call(a, "desktop.click", map[string]any{"x": 1.5, "y": 1}); err == nil {
		t.Fatal("fractional screen coordinate was silently rounded")
	}

	secret := "fixture-secret-sensitive-clipboard"
	call(a, "desktop.write_clipboard", map[string]any{"text": secret})
	value := call(a, "desktop.read_clipboard", nil)["structuredContent"].(map[string]any)
	if value["text"] != secret {
		t.Fatalf("clipboard round trip did not preserve text")
	}
	audit, err := os.ReadFile(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "dotway", "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"tool.call", "screen.capture", "desktop.write_clipboard", "fixture-a", "synthetic-device", "error"} {
		if !bytes.Contains(audit, []byte(expected)) {
			t.Fatalf("audit is missing %q", expected)
		}
	}
	if bytes.Contains(audit, []byte(secret)) || bytes.Contains(audit, []byte(entry["data"].(string))) {
		t.Fatal("desktop content leaked into the audit log")
	}
}

func TestDesktopWatchIsolationAndPolling(t *testing.T) {
	f := &desktopFixture{available: true}
	v := &visionRuntime{backend: f, watches: make(map[desktopActor]desktopWatch)}
	actor := func(name string) context.Context {
		return engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{DeviceID: "fixture-device", Actor: name, ComputerUse: true})
	}
	watch := func(ctx context.Context, args map[string]any) map[string]any {
		t.Helper()
		result, err := v.screenWatchChanges(ctx, args)
		if err != nil {
			t.Fatal(err)
		}
		return result.(map[string]any)["structuredContent"].(map[string]any)
	}
	latest := func(ctx context.Context) string {
		t.Helper()
		result, err := v.screenGetLatest(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return result.(map[string]any)["structuredContent"].(map[string]any)["source"].(string)
	}
	one, two := actor("actor-1"), actor("actor-2")
	if result := watch(one, map[string]any{"interval_ms": 0}); result["enabled"] != true || result["interval_ms"] != 400 {
		t.Fatalf("unexpected enable response %v", result)
	}
	watch(two, map[string]any{"interval_ms": 1600})
	if f.captures != 0 {
		t.Fatal("watch initiated an unsolicited capture")
	}
	if latest(one) != "fresh" || latest(one) != "cache" {
		t.Fatal("first actor did not receive fresh and cached frames in sequence")
	}
	v.frame.capturedAt = time.Now().Add(-700 * time.Millisecond)
	if latest(one) != "fresh" || latest(two) != "fresh" {
		t.Fatal("first actor lost its interval or cached frames crossed actor scopes")
	}
	if result := watch(one, map[string]any{"enabled": false}); result["enabled"] != false || result["interval_ms"] != nil {
		t.Fatalf("unexpected disable response %v", result)
	}
	v.frame.capturedAt = time.Now().Add(-2 * time.Second)
	if latest(two) != "fresh" {
		t.Fatal("disabling one actor changed another actor's polling interval")
	}
	f.available = false
	if _, err := v.screenGetLatest(two, nil); !errors.Is(err, computer.ErrUnavailable) {
		t.Fatalf("cached frame survived native consent loss: %v", err)
	}
	f.available = true
	for i := 0; i < maxDesktopWatches-1; i++ {
		watch(actor(fmt.Sprintf("fixture-%d", i)), nil)
	}
	if _, err := v.screenWatchChanges(actor("overflow"), nil); err == nil {
		t.Fatal("actor watch limit was exceeded")
	}
	scope, _ := desktopScope(two)
	record := v.watches[scope]
	record.lastPoll = time.Now().Add(-maxDesktopWatchIdle - time.Second)
	v.watches[scope] = record
	watch(actor("overflow"), nil)
	if _, exists := v.watches[scope]; exists || len(v.watches) != maxDesktopWatches {
		t.Fatal("idle actor watch was not released")
	}
}

type cancelOnPixelRead struct {
	image.Image
	cancel context.CancelFunc
}

func (m cancelOnPixelRead) At(x, y int) color.Color {
	m.cancel()
	return m.Image.At(x, y)
}

func TestDesktopCancellationPreventsFrameDelivery(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f := &desktopFixture{available: true, captureImage: cancelOnPixelRead{
		Image: image.NewRGBA(image.Rect(0, 0, 4, 4)), cancel: cancel,
	}}
	v := &visionRuntime{backend: f}
	if frame, err := v.capture(ctx, nil); frame != nil || !errors.Is(err, context.Canceled) || v.frame != nil {
		t.Fatalf("canceled PNG encoding published or cached a frame, error=%v", err)
	}

	f.captureImage = nil
	if _, err := v.capture(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	poll, stop := context.WithCancel(t.Context())
	defer stop()
	f.consentCheck = stop
	if frame, err := v.screenGetLatest(poll, nil); frame != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled consent check published a cached frame, error=%v", err)
	}
	if f.captures != 2 {
		t.Fatalf("canceled poll performed a new capture, total=%d", f.captures)
	}
}
