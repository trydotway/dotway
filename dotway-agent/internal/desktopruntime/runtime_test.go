package desktopruntime

import (
	"context"
	"testing"
	"time"
)

func testRuntime(t *testing.T) *Runtime {
	t.Helper()
	r, err := Open(t.Context(), Config{
		Mode: "synthetic", MaxConcurrent: 1, DefaultTimeout: time.Second,
		MaxPixels: 32 << 20, Platform: "test", Architecture: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func testTarget(t *testing.T, r *Runtime) Target {
	t.Helper()
	targets, err := r.Targets(t.Context(), TargetQuery{})
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets=%#v err=%v", targets, err)
	}
	return targets[0]
}

func TestBackpressureRespectsDeadline(t *testing.T) {
	r := testRuntime(t)
	target := testTarget(t, r)

	// Occupy the only slot without starting capture work.
	r.sem <- struct{}{}
	defer func() { <-r.sem }()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	_, err := r.Capture(ctx, CaptureRequest{TargetID: target.ID})
	if err == nil {
		t.Fatal("expected deadline")
	}
	e, ok := err.(*Error)
	if !ok || e.Category != "DEADLINE_EXCEEDED" {
		t.Fatalf("err=%#v", err)
	}
}

func TestResourceLimitUsesCheckedArithmetic(t *testing.T) {
	r := testRuntime(t)
	target := testTarget(t, r)
	tooWide := Rect{X: 0, Y: 0, Width: 1 << 30, Height: 1 << 30}
	_, err := r.Capture(t.Context(), CaptureRequest{TargetID: target.ID, Region: &tooWide})
	if err == nil {
		t.Fatal("expected validation failure")
	}
	// The region is outside the target before multiplication can become a
	// dangerous allocation. Either INVALID_REQUEST or RESOURCE_LIMIT is safe.
	e, ok := err.(*Error)
	if !ok || (e.Category != "INVALID_REQUEST" && e.Category != "RESOURCE_LIMIT") {
		t.Fatalf("err=%#v", err)
	}
}

func TestResetSyntheticTopologyClearsFrames(t *testing.T) {
	r := testRuntime(t)
	target := testTarget(t, r)
	frame, err := r.Capture(t.Context(), CaptureRequest{TargetID: target.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.frames[frame.FrameID]; !ok {
		t.Fatal("frame not registered")
	}
	oldGen := r.topologyGen
	if err := r.ResetSyntheticTopology(); err != nil {
		t.Fatal(err)
	}
	if r.topologyGen <= oldGen || len(r.frames) != 0 {
		t.Fatalf("gen=%d frames=%d", r.topologyGen, len(r.frames))
	}
}

func TestDefaultDeadlineIsBounded(t *testing.T) {
	r, err := Open(t.Context(), Config{Mode: "synthetic", DefaultTimeout: 25 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx, cancel, err := r.bounded(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("bounded context has no deadline")
	}
	left := time.Until(deadline)
	if left <= 0 || left > 30*time.Millisecond {
		t.Fatalf("unexpected timeout %v", left)
	}
}
