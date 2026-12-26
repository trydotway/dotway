package desktopruntime

import (
	"context"
	"testing"
	"time"
)

type fakeRuntimeCaptureClient struct {
	workerGen   uint64
	sessionGen  uint64
	topologyGen uint64
	token       string
	closed      bool
}

func (f *fakeRuntimeCaptureClient) Probe(context.Context) (WorkerProbe, error) {
	return WorkerProbe{Backend: "fake_native", Ready: true, Consent: "granted"}, nil
}
func (f *fakeRuntimeCaptureClient) Enumerate(context.Context, WorkerEnumerateRequest) (WorkerEnumerateResponse, error) {
	return WorkerEnumerateResponse{
		WorkerGeneration: f.workerGen, SessionGeneration: f.sessionGen,
		Targets: []WorkerTarget{{
			Token: f.token, Kind: "display", Bounds: Rect{X: -20, Y: 30, Width: 8, Height: 6},
			Primary: true, ScaleX: 1, ScaleY: 1, TopologyGeneration: f.topologyGen, Label: "fixture",
		}},
	}, nil
}
func (f *fakeRuntimeCaptureClient) Capture(_ context.Context, req WorkerCaptureRequest) (NativeFrame, error) {
	b := Rect{X: -20, Y: 30, Width: 8, Height: 6}
	if req.Region != nil {
		b = *req.Region
	}
	pixels := make([]byte, b.Width*b.Height*4)
	for i := 0; i < len(pixels); i += 4 {
		pixels[i], pixels[i+1], pixels[i+2], pixels[i+3] = 0x25, 0x64, 0xaf, 0xff
	}
	return NativeFrame{
		TargetID: req.Token, SessionGeneration: req.ExpectedSessionGen,
		TopologyGeneration: req.ExpectedTopologyGen, Bounds: b,
		Width: b.Width, Height: b.Height, Stride: b.Width * 4, Pixels: pixels,
		Format: PixelRGBA8, ColorSpace: ColorSRGB, CapturedAt: time.Now(), Initialized: true,
	}, nil
}
func (f *fakeRuntimeCaptureClient) Close(context.Context) error { f.closed = true; return nil }

func TestWorkerBackedRuntimeKeepsNativeTokenOpaqueAndCaptures(t *testing.T) {
	client := &fakeRuntimeCaptureClient{workerGen: 7, sessionGen: 1, topologyGen: 1, token: "native-secret-token"}
	r, err := Open(t.Context(), Config{Mode: "auto", DefaultTimeout: time.Second, MaxPixels: 1024, CaptureClient: client})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	caps, err := r.Capabilities(t.Context())
	if err != nil || !caps.DisplayReady || caps.DisplayBackend != "fake_native" {
		t.Fatalf("caps=%#v err=%v", caps, err)
	}
	targets, err := r.Targets(t.Context(), TargetQuery{Kinds: []string{"display"}})
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets=%#v err=%v", targets, err)
	}
	target := targets[0]
	if target.ID == client.token || target.ID == "" {
		t.Fatalf("native token leaked as TargetID: %q", target.ID)
	}
	region := Rect{X: -18, Y: 32, Width: 3, Height: 2}
	frame, err := r.Capture(t.Context(), CaptureRequest{TargetID: target.ID, Region: &region, Output: Output{Format: "raw_rgba8"}})
	if err != nil {
		t.Fatal(err)
	}
	if frame.TargetID != target.ID || frame.Backend != "capture_worker" || frame.Source != region ||
		frame.OutputWidth != 3 || frame.OutputHeight != 2 || len(frame.Bytes) != 3*2*4 {
		t.Fatalf("frame=%#v", frame)
	}
}

func TestWorkerBackedRuntimeRefreshesTokenButInvalidatesOnTopologyChange(t *testing.T) {
	client := &fakeRuntimeCaptureClient{workerGen: 7, sessionGen: 1, topologyGen: 1, token: "token-a"}
	r, err := Open(t.Context(), Config{Mode: "auto", DefaultTimeout: time.Second, MaxPixels: 1024, CaptureClient: client})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	first, err := r.Targets(t.Context(), TargetQuery{})
	if err != nil || len(first) != 1 {
		t.Fatal(err)
	}
	client.token = "token-b"
	second, err := r.Targets(t.Context(), TargetQuery{})
	if err != nil || second[0].ID != first[0].ID {
		t.Fatalf("stable target changed: %#v %#v err=%v", first, second, err)
	}
	client.topologyGen = 2
	third, err := r.Targets(t.Context(), TargetQuery{})
	if err != nil || third[0].ID == first[0].ID || third[0].TopologyGeneration != 2 {
		t.Fatalf("topology did not invalidate target: %#v err=%v", third, err)
	}
	if _, err := r.Capture(t.Context(), CaptureRequest{TargetID: first[0].ID}); err == nil || categoryOf(err) != "TARGET_CHANGED" {
		t.Fatalf("stale target err=%v", err)
	}
}

func TestWorkerBackedRuntimeCloseOwnsCaptureClient(t *testing.T) {
	client := &fakeRuntimeCaptureClient{workerGen: 7, sessionGen: 1, topologyGen: 1, token: "token"}
	r, err := Open(t.Context(), Config{Mode: "auto", DefaultTimeout: time.Second, CaptureClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if !client.closed {
		t.Fatal("capture client was not closed")
	}
}

type blockingRuntimeCaptureClient struct {
	fakeRuntimeCaptureClient
	started chan struct{}
	release chan struct{}
	calls   int
}

func (f *blockingRuntimeCaptureClient) Capture(ctx context.Context, req WorkerCaptureRequest) (NativeFrame, error) {
	f.calls++
	select {
	case f.started <- struct{}{}:
	default:
	}
	select {
	case <-f.release:
		return f.fakeRuntimeCaptureClient.Capture(ctx, req)
	case <-ctx.Done():
		return NativeFrame{}, ctx.Err()
	}
}

func TestWorkerBackedRuntimeIdleDoesNotAcquireOrEncode(t *testing.T) {
	client := &blockingRuntimeCaptureClient{
		fakeRuntimeCaptureClient: fakeRuntimeCaptureClient{workerGen: 7, sessionGen: 1, topologyGen: 1, token: "idle-token"},
		started:                  make(chan struct{}, 1), release: make(chan struct{}),
	}
	r, err := Open(t.Context(), Config{Mode: "auto", DefaultTimeout: 50 * time.Millisecond, MaxPixels: 1024, CaptureClient: client})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	time.Sleep(25 * time.Millisecond)
	if client.calls != 0 || r.Stats() != (Stats{}) {
		t.Fatalf("idle runtime acquired work: calls=%d stats=%#v", client.calls, r.Stats())
	}
}

func TestWorkerBackedRuntimeCaptureConcurrencyIsBounded(t *testing.T) {
	client := &blockingRuntimeCaptureClient{
		fakeRuntimeCaptureClient: fakeRuntimeCaptureClient{workerGen: 7, sessionGen: 1, topologyGen: 1, token: "bounded-token"},
		started:                  make(chan struct{}, 2), release: make(chan struct{}),
	}
	r, err := Open(t.Context(), Config{Mode: "auto", MaxConcurrent: 1, DefaultTimeout: time.Second, MaxPixels: 1024, CaptureClient: client})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	targets, err := r.Targets(t.Context(), TargetQuery{})
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets=%#v err=%v", targets, err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.Capture(context.Background(), CaptureRequest{TargetID: targets[0].ID})
		done <- err
	}()
	select {
	case <-client.started:
	case <-time.After(time.Second):
		t.Fatal("first capture did not reach worker")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := r.Capture(ctx, CaptureRequest{TargetID: targets[0].ID}); err == nil || categoryOf(err) != "DEADLINE_EXCEEDED" {
		t.Fatalf("second capture was not bounded by concurrency semaphore: %v", err)
	}
	if client.calls != 1 {
		t.Fatalf("second capture reached worker despite semaphore: calls=%d", client.calls)
	}
	close(client.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type kindsCaptureClient struct {
	fakeRuntimeCaptureClient
	windowX int
	frame   func(*NativeFrame)
}

func (f *kindsCaptureClient) Enumerate(_ context.Context, req WorkerEnumerateRequest) (WorkerEnumerateResponse, error) {
	out := WorkerEnumerateResponse{WorkerGeneration: f.workerGen, SessionGeneration: f.sessionGen}
	for _, target := range []WorkerTarget{
		{Token: "display-token", Kind: "display", Bounds: Rect{Width: 8, Height: 6}, Primary: true, ScaleX: 1, ScaleY: 1, TopologyGeneration: f.topologyGen},
		{Token: "window-token", Kind: "window", Bounds: Rect{X: f.windowX, Width: 4, Height: 4}, ScaleX: 1, ScaleY: 1, TopologyGeneration: f.topologyGen},
	} {
		if len(req.Kinds) == 0 || req.Kinds[0] == target.Kind {
			out.Targets = append(out.Targets, target)
		}
	}
	return out, nil
}

func (f *kindsCaptureClient) Capture(ctx context.Context, req WorkerCaptureRequest) (NativeFrame, error) {
	if req.Region == nil {
		req.Region = &Rect{Width: 8, Height: 6}
	}
	frame, err := f.fakeRuntimeCaptureClient.Capture(ctx, req)
	if f.frame != nil {
		f.frame(&frame)
	}
	return frame, err
}

func openKindsRuntime(t *testing.T, client *kindsCaptureClient) *Runtime {
	t.Helper()
	r, err := Open(t.Context(), Config{Mode: "auto", DefaultTimeout: time.Second, MaxPixels: 1024, CaptureClient: client})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func TestWorkerBackedRuntimeQueryForOneKindKeepsOtherTargets(t *testing.T) {
	client := &kindsCaptureClient{fakeRuntimeCaptureClient: fakeRuntimeCaptureClient{workerGen: 7, sessionGen: 1, topologyGen: 1}}
	r := openKindsRuntime(t, client)
	displays, err := r.Targets(t.Context(), TargetQuery{Kinds: []string{"display"}})
	if err != nil || len(displays) != 1 {
		t.Fatalf("displays=%#v err=%v", displays, err)
	}
	windows, err := r.Targets(t.Context(), TargetQuery{Kinds: []string{"window"}})
	if err != nil || len(windows) != 1 || windows[0].Kind != "window" {
		t.Fatalf("windows=%#v err=%v", windows, err)
	}
	if _, err := r.Capture(t.Context(), CaptureRequest{TargetID: displays[0].ID}); err != nil {
		t.Fatalf("window query invalidated the display target: %v", err)
	}
	client.topologyGen = 2
	if _, err := r.Targets(t.Context(), TargetQuery{Kinds: []string{"window"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Capture(t.Context(), CaptureRequest{TargetID: displays[0].ID}); categoryOf(err) != "TARGET_CHANGED" {
		t.Fatalf("topology change kept the old display target: %v", err)
	}
}

func TestWorkerBackedRuntimeReportsActualBackendAndFallback(t *testing.T) {
	client := &kindsCaptureClient{fakeRuntimeCaptureClient: fakeRuntimeCaptureClient{workerGen: 7, sessionGen: 1, topologyGen: 1}}
	client.frame = func(f *NativeFrame) { f.Backend, f.FallbackReason = "gdi", "no_new_present" }
	r := openKindsRuntime(t, client)
	displays, err := r.Targets(t.Context(), TargetQuery{Kinds: []string{"display"}})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := r.Capture(t.Context(), CaptureRequest{TargetID: displays[0].ID})
	if err != nil || frame.Backend != "gdi" || frame.FallbackReason != "no_new_present" {
		t.Fatalf("backend=%q fallback=%q err=%v", frame.Backend, frame.FallbackReason, err)
	}
}

func TestFrameReferencesAreBounded(t *testing.T) {
	r, target, first, _ := inputFixture(t, nil, 4)
	region := Rect{Width: 2, Height: 2}
	var last CaptureResult
	for i := 0; i < 3*maxFrameRefs; i++ {
		var err error
		if last, err = r.Capture(t.Context(), CaptureRequest{TargetID: target.ID, Region: &region}); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.frames) != maxFrameRefs || len(r.frameOrder) != maxFrameRefs {
		t.Fatalf("frames=%d order=%d, want %d", len(r.frames), len(r.frameOrder), maxFrameRefs)
	}
	if _, err := r.Move(t.Context(), MoveInputRequest{Context: actionContext(target, first)}); categoryOf(err) != "TARGET_CHANGED" {
		t.Fatalf("forgotten frame still anchors input: %v", err)
	}
	if _, err := r.Move(t.Context(), MoveInputRequest{Context: actionContext(target, last)}); err != nil {
		t.Fatalf("current frame was forgotten: %v", err)
	}
}
