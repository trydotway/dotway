package computer

import (
	"context"
	"errors"
	"image"
	"image/color"
	"testing"
	"time"

	"dotway.dev/agent/internal/desktopruntime"
)

type udrLegacyFixture struct {
	captures int
	scoped   int
	clicks   int
	types    int
	displays []Display
	active   Window
}

func (f *udrLegacyFixture) CheckCaptureSession(context.Context) error { return nil }
func (f *udrLegacyFixture) Capture(_ context.Context, region *image.Rectangle) (image.Image, error) {
	f.captures++
	r := image.Rect(0, 0, 4, 3)
	if region != nil {
		r = image.Rect(0, 0, region.Dx(), region.Dy())
	}
	img := image.NewRGBA(r)
	img.SetRGBA(0, 0, color.RGBA{R: 0xee, A: 0xff})
	return img, nil
}
func (f *udrLegacyFixture) ActiveWindow(context.Context) (Window, error) { return f.active, nil }
func (f *udrLegacyFixture) WindowAt(context.Context, image.Point) (Window, error) {
	return f.active, nil
}
func (f *udrLegacyFixture) Displays(context.Context) ([]Display, error) { return f.displays, nil }
func (f *udrLegacyFixture) Click(context.Context, image.Point, string, bool) error {
	f.clicks++
	return nil
}
func (f *udrLegacyFixture) Type(context.Context, string, time.Duration) error {
	f.types++
	return nil
}
func (f *udrLegacyFixture) ReadClipboard(context.Context) (string, error) { return "", nil }
func (f *udrLegacyFixture) WriteClipboard(context.Context, string) error  { return nil }
func (f *udrLegacyFixture) CaptureScoped(_ context.Context, region image.Rectangle, allow func(Window) bool) (image.Image, error) {
	f.scoped++
	if allow != nil && !allow(f.active) {
		return nil, ErrScopeDenied
	}
	return image.NewRGBA(image.Rect(0, 0, region.Dx(), region.Dy())), nil
}

type udrWorkerFixture struct {
	targets     []desktopruntime.WorkerTarget
	failCapture bool
}

func (f *udrWorkerFixture) Probe(context.Context) (desktopruntime.WorkerProbe, error) {
	return desktopruntime.WorkerProbe{Backend: "fixture", Ready: true, Consent: "granted"}, nil
}
func (f *udrWorkerFixture) Enumerate(context.Context, desktopruntime.WorkerEnumerateRequest) (desktopruntime.WorkerEnumerateResponse, error) {
	return desktopruntime.WorkerEnumerateResponse{WorkerGeneration: 7, SessionGeneration: 1, Targets: f.targets}, nil
}
func (f *udrWorkerFixture) Capture(_ context.Context, req desktopruntime.WorkerCaptureRequest) (desktopruntime.NativeFrame, error) {
	if f.failCapture {
		return desktopruntime.NativeFrame{}, &desktopruntime.Error{Category: "PROTECTED_CONTENT", Message: "fixture protected"}
	}
	b := desktopruntime.Rect{X: 0, Y: 0, Width: 8, Height: 6}
	if req.Region != nil {
		b = *req.Region
	}
	pix := make([]byte, b.Width*b.Height*4)
	for i := 0; i < len(pix); i += 4 {
		pix[i], pix[i+3] = 0x25, 0xff
	}
	return desktopruntime.NativeFrame{
		TargetID: req.Token, SessionGeneration: 1, TopologyGeneration: 1,
		Bounds: b, Width: b.Width, Height: b.Height, Stride: b.Width * 4,
		Pixels: pix, Format: desktopruntime.PixelRGBA8, ColorSpace: desktopruntime.ColorSRGB,
		CapturedAt: time.Now(), Initialized: true,
	}, nil
}
func (f *udrWorkerFixture) Close(context.Context) error { return nil }

func workerDisplay(token string, x int) desktopruntime.WorkerTarget {
	return desktopruntime.WorkerTarget{
		Token: token, Kind: "display", Bounds: desktopruntime.Rect{X: x, Y: 0, Width: 8, Height: 6},
		Primary: x == 0, ScaleX: 1, ScaleY: 1, TopologyGeneration: 1, Label: token,
	}
}

func workerWindow(token string, bounds desktopruntime.Rect) desktopruntime.WorkerTarget {
	return desktopruntime.WorkerTarget{
		Token: token, Kind: "window", Bounds: bounds,
		ScaleX: 1, ScaleY: 1, TopologyGeneration: 1, Label: "Application Window",
	}
}

func TestUDRAdapterRoutesEligibleCaptureAndKeepsScopedLegacy(t *testing.T) {
	legacy := &udrLegacyFixture{}
	worker := &udrWorkerFixture{targets: []desktopruntime.WorkerTarget{workerDisplay("native-token", 0)}}
	a, err := NewUDRAdapter(t.Context(), legacy, UDRAdapterOptions{CaptureEnabled: true, CaptureClient: worker})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseUDR()

	region := image.Rect(1, 1, 4, 3)
	img, err := a.CaptureNative(t.Context(), &region)
	if err != nil {
		t.Fatal(err)
	}
	if legacy.captures != 0 || img.Bounds().Size() != region.Size() || color.RGBAModel.Convert(img.At(0, 0)).(color.RGBA).R != 0x25 {
		t.Fatalf("UDR route failed legacy=%d bounds=%v", legacy.captures, img.Bounds())
	}
	scoped, err := a.CaptureScoped(t.Context(), region, func(Window) bool { return true })
	if err != nil || scoped.Bounds().Size() != region.Size() || legacy.scoped != 1 {
		t.Fatalf("scoped rollback route failed scoped=%d err=%v", legacy.scoped, err)
	}
}

func TestUDRAdapterScopedWindowBindsAllowIdentityAndWorkerTarget(t *testing.T) {
	active := Window{
		Bounds:   Bounds{X: 0, Y: 0, Width: 8, Height: 6},
		WindowID: "window-a", ScopeID: "scope-a", Controllable: true,
	}
	legacy := &udrLegacyFixture{active: active}
	worker := &udrWorkerFixture{targets: []desktopruntime.WorkerTarget{
		workerWindow("window-token", desktopruntime.Rect{X: 0, Y: 0, Width: 8, Height: 6}),
	}}
	a, err := NewUDRAdapter(t.Context(), legacy, UDRAdapterOptions{CaptureEnabled: true, CaptureClient: worker})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseUDR()

	region := image.Rect(1, 1, 4, 3)
	img, err := a.CaptureScoped(t.Context(), region, func(w Window) bool {
		return w.ScopeID == "scope-a" && w.WindowID == "window-a"
	})
	if err != nil {
		t.Fatal(err)
	}
	if legacy.scoped != 0 || img.Bounds().Size() != region.Size() ||
		color.RGBAModel.Convert(img.At(0, 0)).(color.RGBA).R != 0x25 {
		t.Fatalf("scoped UDR route failed legacy=%d bounds=%v", legacy.scoped, img.Bounds())
	}
	if !a.haveFrame || a.lastTarget.Kind != "window" || a.lastFrame.TargetID != a.lastTarget.ID {
		t.Fatalf("scoped observation was not bound to UDR window target: target=%#v frame=%#v", a.lastTarget, a.lastFrame)
	}
}

func TestUDRAdapterScopedWindowDenialStaysOnScopedLegacyPath(t *testing.T) {
	active := Window{
		Bounds:   Bounds{X: 0, Y: 0, Width: 8, Height: 6},
		WindowID: "window-a", ScopeID: "scope-a", Controllable: true,
	}
	legacy := &udrLegacyFixture{active: active}
	worker := &udrWorkerFixture{targets: []desktopruntime.WorkerTarget{
		workerWindow("window-token", desktopruntime.Rect{X: 0, Y: 0, Width: 8, Height: 6}),
	}}
	a, err := NewUDRAdapter(t.Context(), legacy, UDRAdapterOptions{CaptureEnabled: true, CaptureClient: worker})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseUDR()

	_, err = a.CaptureScoped(t.Context(), image.Rect(1, 1, 4, 3), func(Window) bool { return false })
	if !errors.Is(err, ErrScopeDenied) || legacy.scoped != 1 {
		t.Fatalf("denied scoped capture widened or bypassed allow callback: err=%v scoped=%d", err, legacy.scoped)
	}
}

func TestUDRAdapterScopedSelectedFailureDoesNotFallback(t *testing.T) {
	active := Window{
		Bounds:   Bounds{X: 0, Y: 0, Width: 8, Height: 6},
		WindowID: "window-a", ScopeID: "scope-a", Controllable: true,
	}
	legacy := &udrLegacyFixture{active: active}
	worker := &udrWorkerFixture{
		targets: []desktopruntime.WorkerTarget{
			workerWindow("window-token", desktopruntime.Rect{X: 0, Y: 0, Width: 8, Height: 6}),
		},
		failCapture: true,
	}
	a, err := NewUDRAdapter(t.Context(), legacy, UDRAdapterOptions{CaptureEnabled: true, CaptureClient: worker})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseUDR()

	_, err = a.CaptureScoped(t.Context(), image.Rect(1, 1, 4, 3), func(Window) bool { return true })
	var de *desktopruntime.Error
	if err == nil || !errors.As(err, &de) || de.Category != "PROTECTED_CONTENT" || legacy.scoped != 0 {
		t.Fatalf("selected scoped UDR failure fell back: err=%v scoped=%d", err, legacy.scoped)
	}
}

func TestUDRAdapterFallsBackOnlyForIneligibleAggregate(t *testing.T) {
	legacy := &udrLegacyFixture{}
	worker := &udrWorkerFixture{targets: []desktopruntime.WorkerTarget{workerDisplay("a", 0), workerDisplay("b", 8)}}
	a, err := NewUDRAdapter(t.Context(), legacy, UDRAdapterOptions{CaptureEnabled: true, CaptureClient: worker})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseUDR()
	if _, err := a.Capture(t.Context(), nil); err != nil || legacy.captures != 1 {
		t.Fatalf("aggregate did not use legacy compatibility path: captures=%d err=%v", legacy.captures, err)
	}
}

func TestUDRAdapterDoesNotFallbackAfterSelectedBackendFailure(t *testing.T) {
	legacy := &udrLegacyFixture{}
	worker := &udrWorkerFixture{targets: []desktopruntime.WorkerTarget{workerDisplay("a", 0)}, failCapture: true}
	a, err := NewUDRAdapter(t.Context(), legacy, UDRAdapterOptions{CaptureEnabled: true, CaptureClient: worker})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseUDR()
	_, err = a.Capture(t.Context(), nil)
	var de *desktopruntime.Error
	if err == nil || !errors.As(err, &de) || de.Category != "PROTECTED_CONTENT" || legacy.captures != 0 {
		t.Fatalf("selected UDR failure broadened to legacy: err=%v legacy=%d", err, legacy.captures)
	}
}

type udrInputEvent struct {
	kind   string
	point  desktopruntime.InputPoint
	button string
	down   bool
	key    string
	text   string
}

type udrInputFixture struct{ events []udrInputEvent }

func (f *udrInputFixture) ID() string { return "fixture_input" }
func (f *udrInputFixture) Capabilities() desktopruntime.InputBackendCapabilities {
	return desktopruntime.InputBackendCapabilities{
		Move: true, Click: true, Scroll: true, Drag: true, KeyChord: true, TypeText: true,
		AbsolutePointer: true, ExactTargetFence: true, MaxTextBytes: 1 << 16,
	}
}
func (f *udrInputFixture) PhysicalState(context.Context, desktopruntime.Target) (desktopruntime.PhysicalInputState, error) {
	return desktopruntime.PhysicalInputState{Supported: false}, nil
}
func (f *udrInputFixture) Move(_ context.Context, _ desktopruntime.Target, p desktopruntime.InputPoint) (desktopruntime.InputEffectResult, error) {
	f.events = append(f.events, udrInputEvent{kind: "move", point: p})
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}
func (f *udrInputFixture) Button(_ context.Context, _ desktopruntime.Target, button string, down bool) (desktopruntime.InputEffectResult, error) {
	f.events = append(f.events, udrInputEvent{kind: "button", button: button, down: down})
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}
func (f *udrInputFixture) Scroll(context.Context, desktopruntime.Target, int, int) (desktopruntime.InputEffectResult, error) {
	f.events = append(f.events, udrInputEvent{kind: "scroll"})
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}
func (f *udrInputFixture) Key(_ context.Context, _ desktopruntime.Target, key string, down bool) (desktopruntime.InputEffectResult, error) {
	f.events = append(f.events, udrInputEvent{kind: "key", key: key, down: down})
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}
func (f *udrInputFixture) Text(_ context.Context, _ desktopruntime.Target, value string) (desktopruntime.InputEffectResult, error) {
	f.events = append(f.events, udrInputEvent{kind: "text", text: value})
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}
func (f *udrInputFixture) Close() error { return nil }

func TestUDRAdapterObserveActInvalidatesFrameAndMapsExactPoint(t *testing.T) {
	legacy := &udrLegacyFixture{}
	worker := &udrWorkerFixture{targets: []desktopruntime.WorkerTarget{workerDisplay("a", 0)}}
	input := &udrInputFixture{}
	var fenceStages []desktopruntime.InputFenceStage
	a, err := NewUDRAdapter(t.Context(), legacy, UDRAdapterOptions{
		CaptureEnabled: true, InputEnabled: true, CaptureClient: worker, InputBackend: input,
		InputFence: func(_ context.Context, check desktopruntime.FenceCheck) error {
			fenceStages = append(fenceStages, check.Stage)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseUDR()

	if _, err := a.CaptureNative(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Click(t.Context(), image.Pt(2, 3), "left", false); err != nil {
		t.Fatal(err)
	}
	if len(input.events) != 3 || input.events[0].kind != "move" ||
		input.events[0].point != (desktopruntime.InputPoint{X: 2, Y: 3}) ||
		input.events[1].kind != "button" || !input.events[1].down ||
		input.events[2].kind != "button" || input.events[2].down {
		t.Fatalf("events=%#v", input.events)
	}
	if len(fenceStages) < 3 || fenceStages[0] != desktopruntime.FenceBeforeQueue ||
		fenceStages[1] != desktopruntime.FenceBeforeDispatch {
		t.Fatalf("fence stages=%v", fenceStages)
	}
	// A completed effect invalidates the observation. With UDR input still
	// enabled, the adapter must block rather than silently mix in legacy input.
	before := len(input.events)
	if err := a.Click(t.Context(), image.Pt(2, 3), "left", false); err == nil || !errors.Is(err, ErrInputNotSent) {
		t.Fatalf("stale-frame click was not blocked: %v", err)
	}
	if len(input.events) != before {
		t.Fatalf("stale frame reused by UDR: before=%d after=%d", before, len(input.events))
	}
}

func TestUDRAdapterBlockedBeforeSendKeepsObservationRetryable(t *testing.T) {
	legacy := &udrLegacyFixture{}
	worker := &udrWorkerFixture{targets: []desktopruntime.WorkerTarget{workerDisplay("a", 0)}}
	input := &udrInputFixture{}
	block := true
	a, err := NewUDRAdapter(t.Context(), legacy, UDRAdapterOptions{
		CaptureEnabled: true, InputEnabled: true, CaptureClient: worker, InputBackend: input,
		InputFence: func(_ context.Context, check desktopruntime.FenceCheck) error {
			if block && check.Stage == desktopruntime.FenceBeforeDispatch {
				return &desktopruntime.Error{Category: "STOPPED", Message: "fixture stop"}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseUDR()
	if _, err := a.CaptureNative(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	err = a.Move(t.Context(), image.Pt(1, 1))
	if err == nil || !errors.Is(err, ErrInputNotSent) || len(input.events) != 0 {
		t.Fatalf("blocked action err=%v events=%#v", err, input.events)
	}
	block = false
	if err := a.Move(t.Context(), image.Pt(1, 1)); err != nil {
		t.Fatal(err)
	}
	if len(input.events) != 1 {
		t.Fatalf("retry after proven no-dispatch events=%#v", input.events)
	}
}

func TestUDRAdapterCaptureFenceRecheckedBeforePublish(t *testing.T) {
	legacy := &udrLegacyFixture{}
	worker := &udrWorkerFixture{targets: []desktopruntime.WorkerTarget{workerDisplay("a", 0)}}
	checks := 0
	stopErr := errors.New("fixture capture revoked")
	a, err := NewUDRAdapter(t.Context(), legacy, UDRAdapterOptions{
		CaptureEnabled: true, CaptureClient: worker,
		CaptureFence: func(context.Context) error {
			checks++
			if checks >= 2 {
				return stopErr
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseUDR()
	img, err := a.CaptureNative(t.Context(), nil)
	if !errors.Is(err, stopErr) || img != nil || legacy.captures != 0 || checks != 2 {
		t.Fatalf("capture fence result img=%v err=%v legacy=%d checks=%d", img, err, legacy.captures, checks)
	}
}

func TestUDRAdapterRollbackRestoresLegacyCaptureAndInput(t *testing.T) {
	legacy := &udrLegacyFixture{}
	worker := &udrWorkerFixture{targets: []desktopruntime.WorkerTarget{workerDisplay("a", 0)}}
	input := &udrInputFixture{}
	a, err := NewUDRAdapter(t.Context(), legacy, UDRAdapterOptions{
		CaptureEnabled: true, InputEnabled: true, CaptureClient: worker, InputBackend: input,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseUDR()

	if _, err := a.CaptureNative(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Click(t.Context(), image.Pt(1, 1), "left", false); err != nil {
		t.Fatal(err)
	}
	if legacy.captures != 0 || legacy.clicks != 0 || len(input.events) == 0 {
		t.Fatalf("UDR enabled unexpectedly used legacy: captures=%d clicks=%d events=%d", legacy.captures, legacy.clicks, len(input.events))
	}

	a.SetUDRFeatures(false, false)
	beforeEvents := len(input.events)
	if _, err := a.Capture(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Click(t.Context(), image.Pt(1, 1), "left", false); err != nil {
		t.Fatal(err)
	}
	if err := a.Type(t.Context(), "rollback", 0); err != nil {
		t.Fatal(err)
	}
	if legacy.captures != 1 || legacy.clicks != 1 || legacy.types != 1 {
		t.Fatalf("rollback did not restore legacy path: captures=%d clicks=%d types=%d", legacy.captures, legacy.clicks, legacy.types)
	}
	if len(input.events) != beforeEvents {
		t.Fatalf("rollback still dispatched UDR input: before=%d after=%d", beforeEvents, len(input.events))
	}
	if _, _, ok := a.inputSnapshot(); ok {
		t.Fatal("rollback retained a UDR observation")
	}
}

func TestUDRAdapterObserveActFreshObserveRestoresInputContext(t *testing.T) {
	legacy := &udrLegacyFixture{}
	worker := &udrWorkerFixture{targets: []desktopruntime.WorkerTarget{workerDisplay("a", 0)}}
	input := &udrInputFixture{}
	a, err := NewUDRAdapter(t.Context(), legacy, UDRAdapterOptions{
		CaptureEnabled: true, InputEnabled: true, CaptureClient: worker, InputBackend: input,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseUDR()
	if _, err := a.CaptureNative(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	firstFrame := a.lastFrame.FrameID
	if err := a.Move(t.Context(), image.Pt(1, 1)); err != nil {
		t.Fatal(err)
	}
	if err := a.Move(t.Context(), image.Pt(1, 1)); err == nil || !errors.Is(err, ErrInputNotSent) {
		t.Fatalf("second action without observe was not blocked: %v", err)
	}
	if _, err := a.CaptureNative(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	secondFrame := a.lastFrame.FrameID
	if firstFrame == "" || secondFrame == "" || firstFrame == secondFrame {
		t.Fatalf("fresh observation did not issue a new FrameID: %q %q", firstFrame, secondFrame)
	}
	if err := a.Move(t.Context(), image.Pt(1, 1)); err != nil {
		t.Fatalf("fresh observation did not restore input context: %v", err)
	}
}

func TestUDRAdapterDoesNotRetainPixels(t *testing.T) {
	worker := &udrWorkerFixture{targets: []desktopruntime.WorkerTarget{workerDisplay("a", 0)}}
	a, err := NewUDRAdapter(t.Context(), &udrLegacyFixture{}, UDRAdapterOptions{CaptureEnabled: true, CaptureClient: worker})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseUDR()
	img, err := a.CaptureNative(t.Context(), nil)
	if err != nil || img.Bounds().Dx() != 8 {
		t.Fatalf("img=%v err=%v", img, err)
	}
	if !a.haveFrame || a.lastFrame.FrameID == "" || a.lastFrame.Bytes != nil {
		t.Fatalf("observation retained %d pixel bytes", len(a.lastFrame.Bytes))
	}
}

type movingWindowFixture struct {
	udrLegacyFixture
	reads int
}

func (f *movingWindowFixture) ActiveWindow(context.Context) (Window, error) {
	f.reads++
	w := f.active
	if f.reads > 2 { // after selection and its recheck, before publication
		w.X += 3
	}
	return w, nil
}

func TestUDRAdapterScopedWindowThatMovedIsNotPublished(t *testing.T) {
	legacy := &movingWindowFixture{udrLegacyFixture: udrLegacyFixture{active: Window{
		Bounds: Bounds{Width: 8, Height: 6}, WindowID: "window-a", ScopeID: "scope-a", Controllable: true,
	}}}
	worker := &udrWorkerFixture{targets: []desktopruntime.WorkerTarget{
		workerWindow("window-token", desktopruntime.Rect{Width: 8, Height: 6}),
	}}
	a, err := NewUDRAdapter(t.Context(), legacy, UDRAdapterOptions{CaptureEnabled: true, CaptureClient: worker})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseUDR()
	img, err := a.CaptureScoped(t.Context(), image.Rect(1, 1, 4, 3), func(Window) bool { return true })
	if !errors.Is(err, ErrWindowChanging) || img != nil || a.haveFrame {
		t.Fatalf("moved window was published: img=%v err=%v", img, err)
	}
}
