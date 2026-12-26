package desktopruntime

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

type workerTestBackend struct {
	mu      sync.Mutex
	hang    <-chan struct{}
	resets  int
	closed  bool
	capture int
}

func (b *workerTestBackend) Probe(context.Context) (WorkerProbe, error) {
	return WorkerProbe{Backend: "fixture", Ready: true, Consent: "granted"}, nil
}

func (b *workerTestBackend) Enumerate(context.Context, WorkerEnumerateRequest) ([]WorkerNativeTarget, error) {
	return []WorkerNativeTarget{{
		NativeID: "native-secret-1", Kind: "display", Bounds: Rect{X: -10, Y: 20, Width: 4, Height: 3},
		Primary: true, ScaleX: 1.25, ScaleY: 1.25, TopologyGeneration: 7, Label: "Fixture",
	}}, nil
}

func (b *workerTestBackend) Capture(ctx context.Context, target WorkerNativeTarget, _ WorkerCaptureRequest) (NativeFrame, error) {
	if b.hang != nil {
		<-b.hang // deliberately ignores ctx to model a foreign native hang
	}
	b.mu.Lock()
	b.capture++
	b.mu.Unlock()
	pixels := make([]byte, target.Bounds.Width*target.Bounds.Height*4)
	for i := 0; i < len(pixels); i += 4 {
		pixels[i], pixels[i+1], pixels[i+2], pixels[i+3] = 1, 2, 3, 255
	}
	return NativeFrame{
		TargetID: target.NativeID, SessionGeneration: 9, TopologyGeneration: target.TopologyGeneration,
		Bounds: target.Bounds, Width: target.Bounds.Width, Height: target.Bounds.Height,
		Stride: target.Bounds.Width * 4, Pixels: pixels, Format: PixelRGBA8, ColorSpace: ColorSRGB,
		CapturedAt: time.Now(), Initialized: true,
	}, nil
}

func (b *workerTestBackend) Reset(context.Context, string) error {
	b.mu.Lock()
	b.resets++
	b.mu.Unlock()
	return nil
}

func (b *workerTestBackend) Close() error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	return nil
}

type workerHarness struct {
	client      *WorkerClient
	clientWrite *io.PipeWriter
	clientRead  *io.PipeReader
	serverRead  *io.PipeReader
	serverWrite *io.PipeWriter
	done        chan error
}

func newWorkerHarness(t *testing.T, backend CaptureWorkerBackend) *workerHarness {
	t.Helper()
	serverRead, clientWrite := io.Pipe()
	clientRead, serverWrite := io.Pipe()
	h := &workerHarness{
		clientWrite: clientWrite, clientRead: clientRead,
		serverRead: serverRead, serverWrite: serverWrite, done: make(chan error, 1),
	}
	h.client = NewWorkerClient(clientRead, clientWrite, func() {
		_ = clientWrite.Close()
		_ = clientRead.Close()
	})
	go func() {
		err := ServeCaptureWorker(serverRead, serverWrite, WorkerConfig{
			Build: "test-build", SessionGeneration: 9, Generation: 100, MaxFrameAge: time.Second,
		}, backend)
		_ = serverWrite.Close()
		_ = serverRead.Close()
		h.done <- err
	}()
	t.Cleanup(func() {
		_ = clientWrite.Close()
		_ = clientRead.Close()
		select {
		case <-h.done:
		case <-time.After(time.Second):
		}
	})
	return h
}

func helloHarness(t *testing.T, h *workerHarness) {
	t.Helper()
	resp, err := h.client.Hello(t.Context(), "test-build", 9)
	if err != nil {
		t.Fatalf("hello: %v", err)
	}
	if resp.WorkerGeneration != 100 || resp.Protocol != CaptureWorkerProtocol {
		t.Fatalf("hello response=%#v", resp)
	}
}

func TestCaptureWorkerProtocolRoundTripAndOpaqueToken(t *testing.T) {
	backend := &workerTestBackend{}
	h := newWorkerHarness(t, backend)
	helloHarness(t, h)

	probe, err := h.client.Probe(t.Context())
	if err != nil || !probe.Ready || probe.Backend != "fixture" {
		t.Fatalf("probe=%#v err=%v", probe, err)
	}
	enum, err := h.client.Enumerate(t.Context(), WorkerEnumerateRequest{Kinds: []string{"display"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(enum.Targets) != 1 {
		t.Fatalf("targets=%#v", enum.Targets)
	}
	target := enum.Targets[0]
	if target.Token == "" || target.Token == "native-secret-1" || bytes.Contains([]byte(target.Token), []byte("native-secret")) {
		t.Fatalf("native identity leaked in token %q", target.Token)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	frame, err := h.client.Capture(ctx, WorkerCaptureRequest{
		Token: target.Token, ExpectedWorkerGen: enum.WorkerGeneration,
		ExpectedSessionGen: enum.SessionGeneration, ExpectedTopologyGen: target.TopologyGeneration,
	})
	if err != nil {
		t.Fatal(err)
	}
	if frame.TargetID != target.Token || len(frame.Pixels) != 4*3*4 || frame.Pixels[3] != 255 {
		t.Fatalf("frame=%#v", frame)
	}
	if err := h.client.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-h.done; err != nil {
		t.Fatalf("worker exit=%v", err)
	}
}

func TestCaptureWorkerResetInvalidatesTokens(t *testing.T) {
	backend := &workerTestBackend{}
	h := newWorkerHarness(t, backend)
	helloHarness(t, h)
	enum, err := h.client.Enumerate(t.Context(), WorkerEnumerateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	target := enum.Targets[0]
	reset, err := h.client.Reset(t.Context(), "topology-change")
	if err != nil {
		t.Fatal(err)
	}
	if reset.WorkerGeneration == enum.WorkerGeneration {
		t.Fatal("worker generation did not change")
	}
	_, err = h.client.Capture(t.Context(), WorkerCaptureRequest{
		Token: target.Token, ExpectedWorkerGen: reset.WorkerGeneration,
		ExpectedSessionGen: enum.SessionGeneration, ExpectedTopologyGen: target.TopologyGeneration,
	})
	if err == nil || categoryOf(err) != "TARGET_CHANGED" {
		t.Fatalf("stale token err=%v", err)
	}
}

func TestCaptureWorkerHelloMismatchClosesWorker(t *testing.T) {
	h := newWorkerHarness(t, &workerTestBackend{})
	_, err := h.client.Hello(t.Context(), "wrong-build", 9)
	if err == nil {
		t.Fatal("expected HELLO mismatch")
	}
	select {
	case serverErr := <-h.done:
		if serverErr == nil {
			t.Fatal("worker unexpectedly accepted mismatch")
		}
	case <-time.After(time.Second):
		t.Fatal("worker did not exit after HELLO mismatch")
	}
}

func TestWorkerWireRejectsOversizeBeforeAllocation(t *testing.T) {
	var b bytes.Buffer
	h := workerHeader{
		Magic: workerMagic, Version: CaptureWorkerProtocol, Type: workerTypeCapture,
		RequestIDLen: 1, PayloadLen: workerMaxPayload + 1,
	}
	if err := binary.Write(&b, binary.BigEndian, h); err != nil {
		t.Fatal(err)
	}
	if _, err := readWorkerMessage(&b); err == nil {
		t.Fatal("oversized payload header accepted")
	}
}

func TestWorkerWireRejectsTruncatedFrame(t *testing.T) {
	var b bytes.Buffer
	h := workerHeader{
		Magic: workerMagic, Version: CaptureWorkerProtocol, Type: workerTypeProbe,
		RequestIDLen: 4, MetadataLen: 10,
	}
	if err := binary.Write(&b, binary.BigEndian, h); err != nil {
		t.Fatal(err)
	}
	b.WriteString("req1{}")
	_, err := readWorkerMessage(&b)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err=%v", err)
	}
}

func TestWorkerMetadataStrictNoUnknownOrTrailingJSON(t *testing.T) {
	var dst struct{}
	if err := decodeWorkerMetadata([]byte("{\"Unknown\":1}"), &dst); err == nil {
		t.Fatal("unknown metadata field accepted")
	}
	if err := decodeWorkerMetadata([]byte("{} {}"), &dst); err == nil {
		t.Fatal("trailing JSON accepted")
	}
}

func TestWorkerProtocolViolationReturnsOneErrorThenStops(t *testing.T) {
	h := newWorkerHarness(t, &workerTestBackend{})
	helloHarness(t, h)
	_, err := h.client.call(t.Context(), workerTypeProbe, "bad-meta", map[string]int{"Unexpected": 1}, nil)
	if err == nil || categoryOf(err) != "INVALID_REQUEST" {
		t.Fatalf("err=%v", err)
	}
	select {
	case serverErr := <-h.done:
		if serverErr == nil {
			t.Fatal("protocol violation did not terminate worker")
		}
	case <-time.After(time.Second):
		t.Fatal("worker remained alive after protocol violation")
	}
}

func TestWorkerClientEOFMapsToBackendFailure(t *testing.T) {
	serverRead, clientWrite := io.Pipe()
	clientRead, serverWrite := io.Pipe()
	defer serverRead.Close()
	defer clientWrite.Close()
	client := NewWorkerClient(clientRead, clientWrite, func() {
		_ = clientRead.Close()
		_ = clientWrite.Close()
	})
	go func() {
		msg, _ := readWorkerMessage(serverRead)
		meta, _ := encodeWorkerMetadata(WorkerHelloResponse{
			Protocol: CaptureWorkerProtocol, Build: "test-build", WorkerGeneration: 1, SessionGeneration: 9,
		})
		_ = writeWorkerMessage(serverWrite, workerWireMessage{
			Type: workerTypeHello | workerResponseBit, RequestID: msg.RequestID, Metadata: meta,
		})
		_ = serverWrite.Close() // simulate worker crash/EOF after HELLO
		_ = serverRead.Close()
	}()
	if _, err := client.Hello(t.Context(), "test-build", 9); err != nil {
		t.Fatal(err)
	}
	_, err := client.Probe(t.Context())
	if err == nil || categoryOf(err) != "BACKEND_FAILED" {
		t.Fatalf("EOF err=%v", err)
	}
}

func TestWorkerClientDeadlineAbortsHungForeignCall(t *testing.T) {
	hang := make(chan struct{})
	h := newWorkerHarness(t, &workerTestBackend{hang: hang})
	helloHarness(t, h)
	enum, err := h.client.Enumerate(t.Context(), WorkerEnumerateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	target := enum.Targets[0]
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err = h.client.Capture(ctx, WorkerCaptureRequest{
		Token: target.Token, ExpectedWorkerGen: enum.WorkerGeneration,
		ExpectedSessionGen: enum.SessionGeneration, ExpectedTopologyGen: target.TopologyGeneration,
	})
	if err == nil || categoryOf(err) != "DEADLINE_EXCEEDED" {
		t.Fatalf("hung call err=%v", err)
	}
	close(hang) // let the in-process fixture unwind after parent transport abort
	select {
	case <-h.done:
	case <-time.After(time.Second):
		t.Fatal("worker fixture did not unwind after transport abort")
	}
}
