package main

import (
	"context"
	"image"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/desktopruntime"
)

type fakeCaptureDesktop struct {
	displays      []computer.Display
	active        computer.Window
	sessionErr    error
	scopeErr      error
	nativeCalls   int
	scopedCalls   int
	portalMode    bool
	portalOpen    int
	portalCapture int
	portalClose   int
}

type reportedCaptureDesktop struct {
	*fakeCaptureDesktop
	backend string
}

func (f *reportedCaptureDesktop) DisplayCaptureBackend(context.Context) string { return f.backend }

func (f *fakeCaptureDesktop) Capture(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	return f.CaptureNative(ctx, region)
}
func (f *fakeCaptureDesktop) Displays(context.Context) ([]computer.Display, error) {
	return append([]computer.Display(nil), f.displays...), nil
}
func (f *fakeCaptureDesktop) CheckCaptureSession(context.Context) error { return f.sessionErr }
func (f *fakeCaptureDesktop) Click(context.Context, image.Point, string, bool) error {
	return nil
}
func (f *fakeCaptureDesktop) Type(context.Context, string, time.Duration) error { return nil }
func (f *fakeCaptureDesktop) ReadClipboard(context.Context) (string, error)     { return "", nil }
func (f *fakeCaptureDesktop) WriteClipboard(context.Context, string) error      { return nil }
func (f *fakeCaptureDesktop) ActiveWindow(context.Context) (computer.Window, error) {
	return f.active, nil
}
func (f *fakeCaptureDesktop) WindowAt(context.Context, image.Point) (computer.Window, error) {
	return f.active, nil
}

func (f *fakeCaptureDesktop) CaptureNative(_ context.Context, region *image.Rectangle) (image.Image, error) {
	f.nativeCalls++
	rect := image.Rect(0, 0, f.displays[0].Width, f.displays[0].Height)
	if region != nil {
		rect = image.Rect(0, 0, region.Dx(), region.Dy())
	}
	return image.NewRGBA(rect), nil
}

func (f *fakeCaptureDesktop) CaptureScoped(_ context.Context, region image.Rectangle, allow func(computer.Window) bool) (image.Image, error) {
	f.scopedCalls++
	if f.scopeErr != nil {
		return nil, f.scopeErr
	}
	if !allow(f.active) {
		return nil, computer.ErrScopeDenied
	}
	return image.NewRGBA(image.Rect(0, 0, region.Dx(), region.Dy())), nil
}

func fakeDesktopFixture() *fakeCaptureDesktop {
	return &fakeCaptureDesktop{
		displays: []computer.Display{
			{ID: "D1", Bounds: computer.Bounds{X: -100, Y: 0, Width: 800, Height: 600}, Primary: true},
		},
		active: computer.Window{
			WindowID: "w1", ScopeID: "scope-a", Bounds: computer.Bounds{X: 10, Y: 20, Width: 300, Height: 200},
			Controllable: true,
		},
	}
}

func findWorkerTarget(t *testing.T, targets []desktopruntime.WorkerNativeTarget, kind string) desktopruntime.WorkerNativeTarget {
	t.Helper()
	for _, target := range targets {
		if target.Kind == kind {
			return target
		}
	}
	t.Fatalf("missing target kind %q in %#v", kind, targets)
	return desktopruntime.WorkerNativeTarget{}
}

func TestComputerCaptureWorkerBackendEnumeratesDisplayAndScopedWindow(t *testing.T) {
	fake := fakeDesktopFixture()
	bridge := newComputerCaptureWorkerBackend(fake)

	probe, err := bridge.Probe(t.Context())
	if err != nil || !probe.Ready || probe.Backend != "computer" {
		t.Fatalf("probe=%#v err=%v", probe, err)
	}
	targets, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2 {
		t.Fatalf("targets=%#v", targets)
	}
	display := findWorkerTarget(t, targets, "display")
	window := findWorkerTarget(t, targets, "window")
	if display.Bounds != (desktopruntime.Rect{X: -100, Y: 0, Width: 800, Height: 600}) {
		t.Fatalf("display=%#v", display)
	}
	if window.Label != "Application Window" || window.NativeID == fake.active.WindowID {
		t.Fatalf("window target leaks/invalid=%#v", window)
	}
	if display.TopologyGeneration == 0 || window.TopologyGeneration != display.TopologyGeneration {
		t.Fatalf("topology generation mismatch: %#v %#v", display, window)
	}
}

func TestComputerCaptureWorkerBackendReportsSelectedNativeDisplayBackend(t *testing.T) {
	fake := &reportedCaptureDesktop{fakeCaptureDesktop: fakeDesktopFixture(), backend: "xshm"}
	bridge := newComputerCaptureWorkerBackend(fake)
	probe, err := bridge.Probe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !probe.Ready || probe.Backend != "xshm" {
		t.Fatalf("probe=%#v", probe)
	}
}

func TestComputerCaptureWorkerBackendNativeDisplayAndRegion(t *testing.T) {
	fake := fakeDesktopFixture()
	bridge := newComputerCaptureWorkerBackend(fake)
	targets, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{Kinds: []string{"display"}})
	if err != nil {
		t.Fatal(err)
	}
	display := findWorkerTarget(t, targets, "display")
	region := desktopruntime.Rect{X: -50, Y: 100, Width: 200, Height: 150}
	frame, err := bridge.Capture(t.Context(), display, desktopruntime.WorkerCaptureRequest{
		ExpectedSessionGen: 9, ExpectedTopologyGen: display.TopologyGeneration, Region: &region,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.nativeCalls != 1 || frame.Bounds != region || frame.Width != 200 || frame.Height != 150 ||
		frame.Format != desktopruntime.PixelRGBA8 || !frame.Initialized {
		t.Fatalf("frame=%#v calls=%d", frame, fake.nativeCalls)
	}
}

func TestComputerCaptureWorkerBackendScopedWindowNeverFallsBackToDesktop(t *testing.T) {
	fake := fakeDesktopFixture()
	bridge := newComputerCaptureWorkerBackend(fake)
	targets, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{Kinds: []string{"window"}})
	if err != nil {
		t.Fatal(err)
	}
	window := findWorkerTarget(t, targets, "window")
	frame, err := bridge.Capture(t.Context(), window, desktopruntime.WorkerCaptureRequest{
		ExpectedSessionGen: 9, ExpectedTopologyGen: window.TopologyGeneration,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.scopedCalls != 1 || fake.nativeCalls != 0 || frame.Width != 300 || frame.Height != 200 {
		t.Fatalf("frame=%#v scoped=%d native=%d", frame, fake.scopedCalls, fake.nativeCalls)
	}

	fake.scopeErr = computer.ErrScopeDenied
	_, err = bridge.Capture(t.Context(), window, desktopruntime.WorkerCaptureRequest{
		ExpectedSessionGen: 9, ExpectedTopologyGen: window.TopologyGeneration,
	})
	var de *desktopruntime.Error
	if err == nil || !errorsAsDesktop(err, &de) || de.Category != "SCOPE_DENIED" || fake.nativeCalls != 0 {
		t.Fatalf("scope failure err=%v native=%d", err, fake.nativeCalls)
	}
}

func errorsAsDesktop(err error, out **desktopruntime.Error) bool {
	if err == nil {
		return false
	}
	e, ok := err.(*desktopruntime.Error)
	if ok {
		*out = e
	}
	return ok
}

func TestComputerCaptureWorkerBackendTopologyChangeAndProtectedWindow(t *testing.T) {
	fake := fakeDesktopFixture()
	bridge := newComputerCaptureWorkerBackend(fake)
	first, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	gen1 := findWorkerTarget(t, first, "display").TopologyGeneration

	fake.active.X += 15
	second, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	gen2 := findWorkerTarget(t, second, "display").TopologyGeneration
	if gen2 <= gen1 {
		t.Fatalf("topology generation did not advance: %d -> %d", gen1, gen2)
	}

	fake.active.Elevated = true
	third, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range third {
		if target.Kind == "window" {
			t.Fatalf("elevated window advertised: %#v", target)
		}
	}
}

func TestComputerCaptureWorkerBackendRejectsOutOfTargetRegion(t *testing.T) {
	fake := fakeDesktopFixture()
	bridge := newComputerCaptureWorkerBackend(fake)
	targets, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{Kinds: []string{"display"}})
	if err != nil {
		t.Fatal(err)
	}
	display := findWorkerTarget(t, targets, "display")
	region := desktopruntime.Rect{X: -101, Y: 0, Width: 1, Height: 1}
	_, err = bridge.Capture(t.Context(), display, desktopruntime.WorkerCaptureRequest{
		ExpectedSessionGen: 9, ExpectedTopologyGen: display.TopologyGeneration, Region: &region,
	})
	var de *desktopruntime.Error
	if err == nil || !errorsAsDesktop(err, &de) || de.Category != "INVALID_REQUEST" || fake.nativeCalls != 0 {
		t.Fatalf("err=%v calls=%d", err, fake.nativeCalls)
	}
}

type fakePortalGrant struct {
	parent *fakeCaptureDesktop
	target computer.PortalCaptureTarget
	closed bool
}

func (g *fakePortalGrant) Target() computer.PortalCaptureTarget { return g.target }

func (g *fakePortalGrant) Capture(context.Context) (image.Image, error) {
	if g.closed {
		return nil, computer.ErrUnavailable
	}
	g.parent.portalCapture++
	return image.NewRGBA(image.Rect(0, 0, g.target.Bounds.Width, g.target.Bounds.Height)), nil
}

func (g *fakePortalGrant) Close(context.Context) error {
	if !g.closed {
		g.closed = true
		g.parent.portalClose++
	}
	return nil
}

func (f *fakeCaptureDesktop) ConsentStatus(context.Context) computer.ConsentStatus {
	if !f.portalMode {
		return computer.ConsentStatus{Platform: "fixture", State: "not_required"}
	}
	return computer.ConsentStatus{
		Platform: "wayland", State: "consent_required",
		ScreenCapturePortal: true, QualifiedTargetKinds: []string{"display"},
	}
}

func (f *fakeCaptureDesktop) OpenPortalCapture(context.Context) (computer.PortalCaptureGrant, error) {
	if !f.portalMode {
		return nil, computer.ErrUnavailable
	}
	f.portalOpen++
	return &fakePortalGrant{
		parent: f,
		target: computer.PortalCaptureTarget{
			ID: "pw:9001", Kind: "display", SourceType: 1,
			Bounds: computer.Bounds{X: -20, Y: 30, Width: 640, Height: 480},
		},
	}, nil
}

func TestComputerCaptureWorkerBackendWaylandPortalGrantLifecycle(t *testing.T) {
	fake := fakeDesktopFixture()
	fake.portalMode = true
	fake.sessionErr = computer.ErrUnavailable // portal enumeration must not fall back to X11/session guard.
	bridge := newComputerCaptureWorkerBackend(fake)

	targets, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{Kinds: []string{"display"}})
	if err != nil {
		t.Fatal(err)
	}
	if fake.portalOpen != 1 || fake.nativeCalls != 0 || len(targets) != 1 {
		t.Fatalf("portal enumerate opens=%d native=%d targets=%#v", fake.portalOpen, fake.nativeCalls, targets)
	}
	display := targets[0]
	if display.NativeID != "portal:pw:9001" ||
		display.Bounds != (desktopruntime.Rect{X: -20, Y: 30, Width: 640, Height: 480}) {
		t.Fatalf("portal target=%#v", display)
	}

	frame, err := bridge.Capture(t.Context(), display, desktopruntime.WorkerCaptureRequest{
		ExpectedSessionGen: 9, ExpectedTopologyGen: display.TopologyGeneration,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.portalCapture != 1 || fake.nativeCalls != 0 ||
		frame.Bounds != display.Bounds || frame.Width != 640 || frame.Height != 480 {
		t.Fatalf("portal frame=%#v captures=%d native=%d", frame, fake.portalCapture, fake.nativeCalls)
	}

	region := desktopruntime.Rect{X: -20, Y: 30, Width: 320, Height: 240}
	_, err = bridge.Capture(t.Context(), display, desktopruntime.WorkerCaptureRequest{
		ExpectedSessionGen: 9, ExpectedTopologyGen: display.TopologyGeneration, Region: &region,
	})
	var de *desktopruntime.Error
	if err == nil || !errorsAsDesktop(err, &de) || de.Category != "UNSUPPORTED_TARGET" ||
		fake.portalCapture != 1 {
		t.Fatalf("portal region err=%v captures=%d", err, fake.portalCapture)
	}

	if err := bridge.Reset(t.Context(), "fixture topology reset"); err != nil {
		t.Fatal(err)
	}
	if fake.portalClose != 1 {
		t.Fatalf("portal grant not closed by reset: closes=%d", fake.portalClose)
	}

	if _, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{Kinds: []string{"display"}}); err != nil {
		t.Fatal(err)
	}
	if fake.portalOpen != 2 {
		t.Fatalf("portal grant not reopened after reset: opens=%d", fake.portalOpen)
	}
	if err := bridge.Close(); err != nil {
		t.Fatal(err)
	}
	if fake.portalClose != 2 {
		t.Fatalf("portal grant not closed by backend close: closes=%d", fake.portalClose)
	}
}

func TestComputerCaptureWorkerBackendQueryForOneKindKeepsTheOther(t *testing.T) {
	fake := fakeDesktopFixture()
	bridge := newComputerCaptureWorkerBackend(fake)
	first, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{Kinds: []string{"display"}})
	if err != nil {
		t.Fatal(err)
	}
	display := findWorkerTarget(t, first, "display")
	for i := 0; i < 3; i++ {
		windows, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{Kinds: []string{"window"}})
		if err != nil {
			t.Fatal(err)
		}
		if got := findWorkerTarget(t, windows, "window").TopologyGeneration; got != display.TopologyGeneration {
			t.Fatalf("alternating queries advanced the topology: %d -> %d", display.TopologyGeneration, got)
		}
		if _, err := bridge.Capture(t.Context(), display, desktopruntime.WorkerCaptureRequest{ExpectedSessionGen: 9}); err != nil {
			t.Fatalf("window query dropped the display target: %v", err)
		}
	}
}

func TestComputerCaptureWorkerBackendWindowQueryKeepsPortalGrant(t *testing.T) {
	fake := fakeDesktopFixture()
	fake.portalMode = true
	bridge := newComputerCaptureWorkerBackend(fake)
	if _, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{Kinds: []string{"display"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{Kinds: []string{"window"}}); err != nil {
		t.Fatal(err)
	}
	if fake.portalClose != 0 {
		t.Fatal("a window query revoked the user's display consent")
	}
}

type protectedCaptureDesktop struct{ *fakeCaptureDesktop }

func (protectedCaptureDesktop) WindowCaptureProtected(context.Context, computer.Window) (bool, error) {
	return true, nil
}

func TestComputerCaptureWorkerBackendProtectedWindowIsTyped(t *testing.T) {
	fake := protectedCaptureDesktop{fakeDesktopFixture()}
	bridge := newComputerCaptureWorkerBackend(fake)
	targets, err := bridge.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{Kinds: []string{"window"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = bridge.Capture(t.Context(), findWorkerTarget(t, targets, "window"), desktopruntime.WorkerCaptureRequest{ExpectedSessionGen: 9})
	var de *desktopruntime.Error
	if !errorsAsDesktop(err, &de) || de.Category != "PROTECTED_CONTENT" || fake.scopedCalls != 0 {
		t.Fatalf("protected window err=%v scoped captures=%d", err, fake.scopedCalls)
	}
}
