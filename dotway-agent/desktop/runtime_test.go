package desktop

import (
	"bytes"
	"context"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"reflect"
	"testing"
	"time"
)

func openSynthetic(t *testing.T) *runtimeImpl {
	t.Helper()
	rt, err := Open(t.Context(), Options{Mode: ModeSynthetic, DefaultTimeout: time.Second})
	if err != nil {
		t.Fatalf("Open synthetic: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	impl, ok := rt.(*runtimeImpl)
	if !ok {
		t.Fatalf("unexpected runtime implementation %T", rt)
	}
	return impl
}

func firstTarget(t *testing.T, r Runtime) Target {
	t.Helper()
	targets, err := r.Targets(t.Context(), TargetQuery{})
	if err != nil {
		t.Fatalf("Targets: %v", err)
	}
	if len(targets) != 1 {
		t.Fatalf("got %d targets, want 1", len(targets))
	}
	return targets[0]
}

func TestSyntheticRuntimeContract(t *testing.T) {
	r := openSynthetic(t)
	caps, err := r.Capabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if caps.SessionState != SessionReady || !caps.Display.Ready || caps.Display.Backend != "synthetic" {
		t.Fatalf("unexpected capabilities: %#v", caps)
	}
	if !caps.Input.Ready || caps.Input.Backend != "synthetic" ||
		!caps.Input.Move || !caps.Input.Click || !caps.Input.Scroll || !caps.Input.Drag ||
		!caps.Input.KeyChord || !caps.Input.TypeText || !caps.Input.AbsolutePointer ||
		!caps.Input.ExactTargetFence || !caps.Input.UnicodeText || caps.Input.IME ||
		caps.Input.MaxTextBytes != 64<<10 {
		t.Fatalf("unexpected synthetic input capabilities: %#v", caps.Input)
	}

	target := firstTarget(t, r)
	if target.Kind != TargetDisplay || !target.Primary || target.ID == "" {
		t.Fatalf("unexpected target: %#v", target)
	}
	got, err := r.Display().Capture(t.Context(), CaptureRequest{RequestID: "raw", Target: target.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got.FrameID == "" || got.Target != target.ID || got.Image.Format != FormatRGBA8 {
		t.Fatalf("unexpected result: %#v", got)
	}
	if got.Image.Width != 1280 || got.Image.Height != 720 || got.Image.Stride != 1280*4 {
		t.Fatalf("unexpected geometry: %#v", got.Image)
	}
	if len(got.Image.Bytes) != got.Image.Stride*got.Image.Height {
		t.Fatalf("raw payload length=%d", len(got.Image.Bytes))
	}
	if got.Transform.Source != target.Bounds || got.Transform.ScaleX != 1 || got.Transform.ScaleY != 1 {
		t.Fatalf("unexpected transform: %#v", got.Transform)
	}
	if got.Freshness != FreshnessFresh {
		t.Fatalf("freshness=%q", got.Freshness)
	}
}

func TestSyntheticEncodedAndResize(t *testing.T) {
	r := openSynthetic(t)
	target := firstTarget(t, r)

	for _, tc := range []struct {
		format  ImageFormat
		quality int
	}{
		{FormatPNG, 0},
		{FormatJPEG, 80},
	} {
		got, err := r.Display().Capture(t.Context(), CaptureRequest{
			RequestID: string(tc.format),
			Target:    target.ID,
			Region:    &Rect{X: 10, Y: 20, Width: 640, Height: 360},
			Output:    Output{Format: tc.format, MaxWidth: 320, MaxHeight: 200, Quality: tc.quality},
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.format, err)
		}
		if got.Image.Width != 320 || got.Image.Height != 180 {
			t.Fatalf("%s geometry=%dx%d", tc.format, got.Image.Width, got.Image.Height)
		}
		img, _, err := image.Decode(bytes.NewReader(got.Image.Bytes))
		if err != nil {
			t.Fatalf("%s decode: %v", tc.format, err)
		}
		if img.Bounds().Dx() != 320 || img.Bounds().Dy() != 180 {
			t.Fatalf("%s decoded bounds=%v", tc.format, img.Bounds())
		}
		if got.Transform.ScaleX != 2 || got.Transform.ScaleY != 2 {
			t.Fatalf("%s transform=%#v", tc.format, got.Transform)
		}
	}
}

func TestCaptureValidationAndContext(t *testing.T) {
	r := openSynthetic(t)
	target := firstTarget(t, r)
	cases := []struct {
		name string
		req  CaptureRequest
		cat  ErrorCategory
	}{
		{"empty target", CaptureRequest{}, CategoryInvalidRequest},
		{"unknown target", CaptureRequest{Target: "not-a-target"}, CategoryTargetChanged},
		{"outside region", CaptureRequest{Target: target.ID, Region: &Rect{X: -1, Y: 0, Width: 5, Height: 5}}, CategoryInvalidRequest},
		{"empty region", CaptureRequest{Target: target.ID, Region: &Rect{X: 0, Y: 0}}, CategoryInvalidRequest},
		{"bad format", CaptureRequest{Target: target.ID, Output: Output{Format: "gif"}}, CategoryInvalidRequest},
		{"bad quality raw", CaptureRequest{Target: target.ID, Output: Output{Quality: 80}}, CategoryInvalidRequest},
		{"bad quality jpeg", CaptureRequest{Target: target.ID, Output: Output{Format: FormatJPEG, Quality: 101}}, CategoryInvalidRequest},
		{"bad output bound", CaptureRequest{Target: target.ID, Output: Output{MaxWidth: 20000}}, CategoryInvalidRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := r.Display().Capture(t.Context(), tc.req)
			if err == nil || Category(err) != tc.cat {
				t.Fatalf("err=%v category=%q want %q", err, Category(err), tc.cat)
			}
		})
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.Display().Capture(ctx, CaptureRequest{Target: target.ID}); err == nil || Category(err) != CategoryCanceled {
		t.Fatalf("canceled capture: %v", err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), time.Nanosecond)
	defer cancel()
	time.Sleep(time.Millisecond)
	if _, err := r.Display().Capture(ctx, CaptureRequest{Target: target.ID}); err == nil || Category(err) != CategoryDeadlineExceeded {
		t.Fatalf("deadline capture: %v", err)
	}
}

func TestTopologyInvalidatesTargetAndFrame(t *testing.T) {
	r := openSynthetic(t)
	target := firstTarget(t, r)
	frame, err := r.Display().Capture(t.Context(), CaptureRequest{Target: target.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.core.ResetSyntheticTopology(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Display().Capture(t.Context(), CaptureRequest{Target: target.ID}); err == nil || Category(err) != CategoryTargetChanged {
		t.Fatalf("stale target capture err=%v", err)
	}
	rec, err := r.Input().Move(t.Context(), MoveRequest{
		Context: ActionContext{
			Target: target.ID, Frame: frame.FrameID,
			SessionGeneration: target.SessionGeneration, TopologyGeneration: target.TopologyGeneration,
		},
	})
	if err == nil || rec.Phase != DispatchBlockedBeforeSend || Category(err) != CategoryTargetChanged {
		t.Fatalf("stale input receipt=%#v err=%v", rec, err)
	}
	next := firstTarget(t, r)
	if next.ID == target.ID || next.TopologyGeneration <= target.TopologyGeneration {
		t.Fatalf("topology did not issue a new target: old=%#v new=%#v", target, next)
	}
}

func TestSyntheticClickReceiptIsDispatchTruthNotSemanticTruth(t *testing.T) {
	r := openSynthetic(t)
	target := firstTarget(t, r)
	frame, err := r.Display().Capture(t.Context(), CaptureRequest{Target: target.ID})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := r.Input().Click(t.Context(), ClickRequest{
		RequestID: "click-1",
		Context: ActionContext{
			Target: target.ID, Frame: frame.FrameID,
			SessionGeneration: target.SessionGeneration, TopologyGeneration: target.TopologyGeneration,
		},
		Point: Point{X: 10, Y: 10}, Button: ButtonLeft, Count: 1,
	})
	if err != nil {
		t.Fatalf("click: %v", err)
	}
	if rec.RequestID != "click-1" || rec.ActionID == "" || rec.Phase != DispatchSequenceCompleted ||
		rec.Cleanup != CleanupNotNeeded || rec.Backend != "synthetic" || rec.Category != "" {
		t.Fatalf("receipt=%#v", rec)
	}
}

func TestAutoModeIsLocalAndUnavailableUntilNativeAdapters(t *testing.T) {
	rt, err := Open(t.Context(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	caps, err := rt.Capabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if caps.SessionState != SessionUnavailable || caps.Display.Ready || caps.Input.Ready {
		t.Fatalf("unexpected auto capabilities: %#v", caps)
	}
	targets, err := rt.Targets(t.Context(), TargetQuery{})
	if err != nil || len(targets) != 0 {
		t.Fatalf("auto targets=%v err=%v", targets, err)
	}
}

func TestCloseIsIdempotentAndFencesWork(t *testing.T) {
	r := openSynthetic(t)
	target := firstTarget(t, r)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	caps, err := r.Capabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if caps.SessionState != SessionClosed {
		t.Fatalf("state=%q", caps.SessionState)
	}
	if _, err := r.Targets(t.Context(), TargetQuery{}); err == nil || Category(err) != CategorySessionUnavailable {
		t.Fatalf("targets after close err=%v", err)
	}
	if _, err := r.Display().Capture(t.Context(), CaptureRequest{Target: target.ID}); err == nil || Category(err) != CategorySessionUnavailable {
		t.Fatalf("capture after close err=%v", err)
	}
}

func TestPublicTypesDoNotExposeNativeAuthorityOrStreamingControls(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeOf(Target{}),
		reflect.TypeOf(ActionContext{}),
		reflect.TypeOf(CaptureRequest{}),
		reflect.TypeOf(Output{}),
		reflect.TypeOf(Options{}),
	} {
		for i := 0; i < typ.NumField(); i++ {
			switch typ.Field(i).Name {
			case "HWND", "XID", "CGWindowID", "PID", "NativeHandle", "ScanCode", "KeyCode",
				"FPS", "FrameRate", "Stream", "Subscription", "Watch", "Interval":
				t.Fatalf("%s exposes forbidden field %s", typ, typ.Field(i).Name)
			}
		}
	}
	input := reflect.TypeOf((*InputRuntime)(nil)).Elem()
	for _, forbidden := range []string{"ButtonDown", "ButtonUp", "SendNative", "SendScanCode", "RawEvent"} {
		if _, ok := input.MethodByName(forbidden); ok {
			t.Fatalf("InputRuntime exposes forbidden method %s", forbidden)
		}
	}
}

func TestErrorCategoriesStable(t *testing.T) {
	categories := []ErrorCategory{
		CategoryInvalidRequest, CategoryNotAuthorized, CategoryConsentRequired, CategoryScopeDenied,
		CategorySessionUnavailable, CategoryProtectedContent, CategoryUnsupportedTarget, CategoryTargetChanged,
		CategoryBackendUnavailable, CategoryBackendFailed, CategoryFrameInvalid, CategoryFrameNotFresh,
		CategoryResourceLimit, CategoryDeadlineExceeded, CategoryCanceled, CategoryStopped,
		CategoryInputUnavailable, CategoryInputConflict, CategoryInputBlockedBeforeSend, CategoryInputOutcomeUnknown,
	}
	seen := map[ErrorCategory]bool{}
	for _, c := range categories {
		if c == "" || seen[c] {
			t.Fatalf("invalid/duplicate category %q", c)
		}
		seen[c] = true
		err := &Error{Category: c, Retryable: c == CategoryDeadlineExceeded}
		if Category(err) != c {
			t.Fatalf("Category(%q)=%q", c, Category(err))
		}
	}
	if len(seen) != 20 {
		t.Fatalf("category count=%d", len(seen))
	}
}

func TestIdleFixture60Seconds(t *testing.T) {
	if testing.Short() {
		t.Skip("60-second idle fixture skipped in short mode")
	}
	if v := os.Getenv("UDR_IDLE_60S"); v != "1" {
		t.Skip("set UDR_IDLE_60S=1 for release idle fixture")
	}
	r := openSynthetic(t)
	before := r.core.Stats()
	timer := time.NewTimer(60 * time.Second)
	defer timer.Stop()
	select {
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	case <-timer.C:
	}
	after := r.core.Stats()
	if after != before {
		t.Fatalf("idle runtime performed work: before=%+v after=%+v", before, after)
	}
}

func TestPublicInputFenceAndInvalidModifier(t *testing.T) {
	var stages []InputFenceStage
	rt, err := Open(t.Context(), Options{
		Mode: ModeSynthetic,
		InputFence: func(_ context.Context, check InputFenceCheck) error {
			stages = append(stages, check.Stage)
			if check.ExpectedContext != "scope-public" || check.FenceGeneration != 7 {
				return &Error{Category: CategoryScopeDenied, Message: "bad public fence context"}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	target := firstTarget(t, rt)
	frame, err := rt.Display().Capture(t.Context(), CaptureRequest{Target: target.ID})
	if err != nil {
		t.Fatal(err)
	}
	ac := ActionContext{
		Target: target.ID, Frame: frame.FrameID,
		SessionGeneration: target.SessionGeneration, TopologyGeneration: target.TopologyGeneration,
		ExpectedContext: "scope-public", FenceGeneration: 7,
	}
	rec, err := rt.Input().Move(t.Context(), MoveRequest{
		Context: ac, Point: Point{X: 5, Y: 6},
	})
	if err != nil || rec.Phase != DispatchSequenceCompleted {
		t.Fatalf("move receipt=%#v err=%v", rec, err)
	}
	if len(stages) < 2 || stages[0] != FenceBeforeQueue || stages[1] != FenceBeforeDispatch {
		t.Fatalf("stages=%v", stages)
	}

	rec, err = rt.Input().Key(t.Context(), KeyRequest{
		Context: ActionContext{
			Target: target.ID, SessionGeneration: target.SessionGeneration,
			TopologyGeneration: target.TopologyGeneration,
			ExpectedContext:    "scope-public", FenceGeneration: 7,
		},
		Chord: KeyChord{Key: "s", Mods: Modifier(1 << 7)},
	})
	if err == nil || Category(err) != CategoryInvalidRequest || rec.Phase != DispatchBlockedBeforeSend {
		t.Fatalf("invalid modifier receipt=%#v err=%v", rec, err)
	}
}

func TestOpenRejectsNilContextAndOversizedInputQueue(t *testing.T) {
	if _, err := Open(nil, Options{}); err == nil || Category(err) != CategoryInvalidRequest {
		t.Fatalf("nil context err=%v", err)
	}
	if _, err := Open(t.Context(), Options{Mode: ModeSynthetic, MaxInputQueue: 65}); err == nil || Category(err) != CategoryInvalidRequest {
		t.Fatalf("oversized queue err=%v", err)
	}
}
