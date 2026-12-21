package tools

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

func TestW12GetLatestNeverReturnsRetainedPixelsAfterLocalStop(t *testing.T) {
	backend := &w12WatchBackend{}
	blocked := atomic.Bool{}
	var revision atomic.Int64
	revision.Store(700)
	v := &visionRuntime{
		backend: backend, calls: make(chan struct{}, 1), watches: make(map[desktopActor]*desktopWatch),
		blocked: blocked.Load, stateRevision: revision.Load,
	}
	sessionDone := make(chan struct{})
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{
		DeviceID: "fixture-device", Actor: "fixture-owner", ComputerUse: true, SessionDone: sessionDone,
	})
	if _, err := v.screenWatchChanges(ctx, map[string]any{"enabled": true, "interval_ms": 3000, "format": "png"}); err != nil {
		t.Fatal(err)
	}
	blocked.Store(true)
	revision.Store(701)
	result, err := v.screenGetLatest(ctx, nil)
	close(sessionDone)
	if err == nil || !errors.Is(err, computer.ErrComputerUseDisabled) {
		t.Fatalf("Local Stop did not block retained pixels: result=%v err=%v", result, err)
	}
	v.watchMu.Lock()
	defer v.watchMu.Unlock()
	if len(v.watches) != 0 || v.frame != nil {
		t.Fatalf("Local Stop retained watcher/cache state: watches=%d frame=%v", len(v.watches), v.frame != nil)
	}
}

func TestW12GetLatestRejectsFrameFromPreviousSessionLease(t *testing.T) {
	backend := &w12WatchBackend{}
	var revision atomic.Int64
	revision.Store(800)
	v := &visionRuntime{
		backend: backend, calls: make(chan struct{}, 1), watches: make(map[desktopActor]*desktopWatch),
		blocked: func() bool { return false }, stateRevision: revision.Load,
	}
	firstSession := make(chan struct{})
	firstCtx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{
		DeviceID: "fixture-device", Actor: "fixture-owner", ComputerUse: true, SessionDone: firstSession,
	})
	if _, err := v.screenWatchChanges(firstCtx, map[string]any{"enabled": true, "interval_ms": 3000, "format": "png"}); err != nil {
		t.Fatal(err)
	}
	secondSession := make(chan struct{})
	secondCtx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{
		DeviceID: "fixture-device", Actor: "fixture-owner", ComputerUse: true, SessionDone: secondSession,
	})
	result, err := v.screenGetLatest(secondCtx, nil)
	close(firstSession)
	close(secondSession)
	if err != nil {
		t.Fatal(err)
	}
	source := result.(map[string]any)["structuredContent"].(map[string]any)["source"]
	if source == "watch" || source == "cache" {
		t.Fatalf("previous-session pixels were returned under a new lease: source=%v", source)
	}
}

func TestW12GetLatestRejectsFrameAfterScopeGenerationChange(t *testing.T) {
	backend := &w12WatchBackend{}
	grants := &fakeGrants{granted: map[string]bool{}}
	grants.generation = 11
	var revision atomic.Int64
	revision.Store(900)
	v := &visionRuntime{
		backend: backend, scopes: grants, calls: make(chan struct{}, 1), watches: make(map[desktopActor]*desktopWatch),
		blocked: func() bool { return false }, stateRevision: revision.Load,
	}
	sessionDone := make(chan struct{})
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{
		DeviceID: "fixture-device", Actor: "fixture-owner", ComputerUse: true, SessionDone: sessionDone,
	})
	if _, err := v.screenWatchChanges(ctx, map[string]any{"enabled": true, "interval_ms": 3000, "format": "png"}); err != nil {
		t.Fatal(err)
	}
	grants.generation = 12
	result, err := v.screenGetLatest(ctx, nil)
	close(sessionDone)
	if err != nil {
		t.Fatal(err)
	}
	source := result.(map[string]any)["structuredContent"].(map[string]any)["source"]
	if source == "watch" || source == "cache" {
		t.Fatalf("pixels from a previous scope generation were returned: source=%v", source)
	}
}

func TestW12WatcherSkipsBusyCoordinatorTicksWithoutBacklog(t *testing.T) {
	backend := &w12WatchBackend{}
	v := &visionRuntime{
		backend: backend, calls: make(chan struct{}, 1), watches: make(map[desktopActor]*desktopWatch),
		blocked: func() bool { return false },
	}
	sessionDone := make(chan struct{})
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{
		DeviceID: "fixture-device", Actor: "fixture-owner", ComputerUse: true, SessionDone: sessionDone,
	})
	if _, err := v.screenWatchChanges(ctx, map[string]any{"enabled": true, "interval_ms": 400, "format": "png"}); err != nil {
		t.Fatal(err)
	}
	release, err := v.acquireCaptureSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(950 * time.Millisecond) // more than two watcher ticks
	if got := backend.captures.Load(); got != 1 {
		release()
		close(sessionDone)
		t.Fatalf("watcher queued capture while coordinator busy: captures=%d want initial 1", got)
	}
	release()
	waitForW12(t, time.Second, func() bool { return backend.captures.Load() >= 2 })
	time.Sleep(100 * time.Millisecond)
	close(sessionDone)
	if got := backend.captures.Load(); got != 2 {
		t.Fatalf("watcher replayed skipped ticks after coordinator release: captures=%d want 2", got)
	}
}
