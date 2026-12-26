package computer

import (
	"image"
	"image/jpeg"
	"io"
	"os"
	"runtime"
	"slices"
	"testing"
	"time"
	"unsafe"
)

const (
	nativePerfMode    = "DOTWAY_NATIVE_FIXTURE_PERF"
	nativePerfScript  = "0123456789abcdefghijklmnopqrstuv"
	nativePerfWarmup  = 3
	nativePerfSamples = 20
)

func TestNativeWindowsNFR001Performance(t *testing.T) {
	if os.Getenv(nativePerfMode) != "1" {
		t.Skip("set DOTWAY_NATIVE_FIXTURE_PERF=1 with the normal consented native fixture lease")
	}
	if os.Getenv(fixtureMode) != "consented" {
		t.Fatal("native performance fixture requires DOTWAY_NATIVE_FIXTURE_MODE=consented")
	}
	if _, _, err := nativeFixturePreflight(t.Context(), "consented"); err != nil {
		t.Fatal(err)
	}

	title := "Dotway NFR-001 fixture"
	child := startNativeChild(t, title)
	ready := child.next(t, "ready")
	desktop := New()
	ctx := t.Context()
	waitNativeForeground(t, desktop, title, ready.Window)

	owner, err := desktop.ActiveWindow(ctx)
	if err != nil || owner.Title != title || owner.Bounds != ready.Window {
		t.Fatalf("could not bind native performance window: %+v / %v", owner, err)
	}
	scoped, ok := desktop.(ScopedDesktop)
	if !ok {
		t.Fatal("Windows backend does not expose scoped capture")
	}
	captureBackend, damageSignal := "unknown", "unknown"
	if reporter, ok := desktop.(CaptureFeatureReporter); ok {
		captureBackend, damageSignal = reporter.CaptureFeatures(ctx)
	}
	allow := func(w Window) bool { return SameSemanticWindow(owner, w) }
	region := image.Rect(owner.X, owner.Y, owner.X+owner.Width, owner.Y+owner.Height)

	captureSamples := make([]time.Duration, 0, nativePerfSamples)
	for i := 0; i < nativePerfWarmup+nativePerfSamples; i++ {
		checkFixtureForeground(t, desktop, title, ready.Window)
		started := time.Now()
		frame, err := scoped.CaptureScoped(ctx, region, allow)
		if err != nil {
			t.Fatalf("scoped capture sample %d: %v", i, err)
		}
		if err := jpeg.Encode(io.Discard, frame, &jpeg.Options{Quality: 80}); err != nil {
			t.Fatalf("JPEG encode sample %d: %v", i, err)
		}
		elapsed := time.Since(started)
		if i >= nativePerfWarmup {
			captureSamples = append(captureSamples, elapsed)
		}
	}

	typeSamples := make([]time.Duration, 0, nativePerfSamples)
	for i := 0; i < nativePerfWarmup+nativePerfSamples; i++ {
		checkFixtureForeground(t, desktop, title, ready.Window)
		started := time.Now()
		if err := desktop.Type(ctx, nativePerfScript, 0); err != nil {
			t.Fatalf("32-character type sample %d: %v", i, err)
		}
		elapsed := time.Since(started)
		child.next(t, "perf_typed") // verification IPC is intentionally outside the KPI.
		if i >= nativePerfWarmup {
			typeSamples = append(typeSamples, elapsed)
		}
	}

	captureP50, captureP95 := nativePercentiles(captureSamples)
	typeP50, typeP95 := nativePercentiles(typeSamples)
	maxEdge := max(region.Dx(), region.Dy())
	formalCaptureSize := maxEdge == 1456
	evidence(t, "nfr001_windows_native", map[string]any{
		"capture_backend":            captureBackend,
		"damage_signal":              damageSignal,
		"frame_width":                region.Dx(),
		"frame_height":               region.Dy(),
		"frame_max_edge":             maxEdge,
		"formal_1456_edge":           formalCaptureSize,
		"warmups":                    nativePerfWarmup,
		"samples":                    nativePerfSamples,
		"capture_encode_p50_us":      captureP50.Microseconds(),
		"capture_encode_p95_us":      captureP95.Microseconds(),
		"type_32_p50_us":             typeP50.Microseconds(),
		"type_32_p95_us":             typeP95.Microseconds(),
		"wgc_fixture_enabled":        wgcEnabled(),
		"dxgi_dirty_fixture_enabled": dxgiDirtyEnabled(),
	})
	t.Logf(
		"NFR-001 native Windows backend=%s damage=%s frame=%dx%d max_edge=%d formal1456=%v capture+JPEG p50=%s p95=%s type32 p50=%s p95=%s",
		captureBackend, damageSignal, region.Dx(), region.Dy(), maxEdge, formalCaptureSize,
		captureP50, captureP95, typeP50, typeP95,
	)
}

const (
	nativeDXGIPerfMode     = "DOTWAY_NATIVE_FIXTURE_DXGI_PERF"
	nativeSessionGuardMode = "DOTWAY_NATIVE_FIXTURE_SESSION_GUARD_PERF"
)

func nativeWindowsHandleCount(t *testing.T) uint32 {
	t.Helper()
	process, _, _ := kernel.NewProc("GetCurrentProcess").Call()
	if process == 0 {
		t.Fatal("GetCurrentProcess failed")
	}
	var count uint32
	ok, _, err := kernel.NewProc("GetProcessHandleCount").Call(process, uintptr(unsafe.Pointer(&count)))
	if ok == 0 {
		t.Fatalf("GetProcessHandleCount failed: %v", err)
	}
	return count
}

func TestNativeWindowsSessionGuardHandleStability(t *testing.T) {
	if os.Getenv(nativeSessionGuardMode) != "1" {
		t.Skip("set DOTWAY_NATIVE_FIXTURE_SESSION_GUARD_PERF=1 on the authorized Windows fixture")
	}
	if os.Getenv(fixtureMode) != "consented" {
		t.Fatal("session guard performance fixture requires consented mode")
	}
	if _, _, err := nativeFixturePreflight(t.Context(), "consented"); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	// Let the runtime/session guard resolve its one-time Windows procedures and
	// thread state before measuring handle stability.
	for i := 0; i < 100; i++ {
		end, err := beginWindows(ctx)
		if err != nil {
			t.Fatalf("session guard warmup %d: %v", i, err)
		}
		end()
	}
	runtime.GC()
	time.Sleep(20 * time.Millisecond)

	handlesWarm := nativeWindowsHandleCount(t)
	checkpoints := map[int]uint32{}
	const calls = 10000
	for i := 0; i < calls; i++ {
		end, err := beginWindows(ctx)
		if err != nil {
			t.Fatalf("session guard call %d: %v", i, err)
		}
		end()
		switch i + 1 {
		case 100, 1000, 5000, 10000:
			checkpoints[i+1] = nativeWindowsHandleCount(t)
		}
	}
	handlesAfter := nativeWindowsHandleCount(t)
	evidence(t, "windows_session_guard_handle_stability", map[string]any{
		"calls": calls, "handles_warm": handlesWarm, "handles_after": handlesAfter,
		"handles_100": checkpoints[100], "handles_1000": checkpoints[1000],
		"handles_5000": checkpoints[5000], "handles_10000": checkpoints[10000],
	})
	if handlesAfter > handlesWarm+8 {
		t.Fatalf("Windows session guard handle count grew after warmup: warm=%d after=%d", handlesWarm, handlesAfter)
	}
}

func TestNativeWindowsDXGIControlledResetRecovery(t *testing.T) {
	if os.Getenv(nativeDXGIPerfMode) != "1" {
		t.Skip("set DOTWAY_NATIVE_FIXTURE_DXGI_PERF=1 on the authorized Windows DXGI fixture")
	}
	if os.Getenv(fixtureMode) != "consented" || !dxgiCaptureEnabled() {
		t.Fatal("DXGI reset fixture requires consented mode and explicit DXGI capture gate")
	}
	if _, _, err := nativeFixturePreflight(t.Context(), "consented"); err != nil {
		t.Fatal(err)
	}
	resetDXGICaptureSessions()
	t.Cleanup(resetDXGICaptureSessions)

	title := "Dotway DXGI reset fixture"
	child := startNativeChild(t, title)
	ready := child.next(t, "ready")
	desktop := New()
	ctx := t.Context()
	waitNativeForeground(t, desktop, title, ready.Window)

	native, ok := desktop.(NativeCapturer)
	if !ok {
		t.Fatal("Windows backend does not expose NativeCapturer")
	}
	displays, err := desktop.Displays(ctx)
	if err != nil || len(displays) != 1 {
		t.Fatalf("DXGI reset fixture requires exactly one display: %v / %d", err, len(displays))
	}
	display := displays[0].Bounds.rectangle()
	patch := ready.Region.rectangle()
	point := image.Pt(
		patch.Min.X+patch.Dx()/2-display.Min.X,
		patch.Min.Y+patch.Dy()/2-display.Min.Y,
	)
	first, err := native.CaptureNative(ctx, &display)
	if err != nil || first == nil {
		t.Fatalf("DXGI reset seed capture failed: %v", err)
	}
	checkFixtureColor(t, first, point)

	resetDXGICaptureSessions()
	started := time.Now()
	recovered, err := native.CaptureNative(ctx, &display)
	recovery := time.Since(started)
	if err != nil || recovered == nil || recovered.Bounds().Size() != display.Size() {
		t.Fatalf("DXGI controlled reset recovery failed: image=%v err=%v", recovered, err)
	}
	checkFixtureColor(t, recovered, point)
	evidence(t, "dxgi_controlled_reset_recovery", map[string]any{
		"backend":     "dxgi_desktop_duplication",
		"recovery_us": recovery.Microseconds(),
		"target_ms":   3000,
		"recovered":   true,
	})
	if recovery > 3*time.Second {
		t.Fatalf("DXGI controlled reset recovery exceeded 3s target: %s", recovery)
	}
}

func TestNativeWindowsDXGICapturePerformanceAndSoak(t *testing.T) {
	if os.Getenv(nativeDXGIPerfMode) != "1" {
		t.Skip("set DOTWAY_NATIVE_FIXTURE_DXGI_PERF=1 on the authorized Windows DXGI fixture")
	}
	if os.Getenv(fixtureMode) != "consented" || !dxgiCaptureEnabled() {
		t.Fatal("DXGI performance fixture requires consented mode and the explicit DXGI capture gate")
	}
	if _, _, err := nativeFixturePreflight(t.Context(), "consented"); err != nil {
		t.Fatal(err)
	}

	resetDXGICaptureSessions()
	t.Cleanup(resetDXGICaptureSessions)

	title := "Dotway DXGI performance fixture"
	child := startNativeChild(t, title)
	ready := child.next(t, "ready")
	desktop := New()
	ctx := t.Context()
	waitNativeForeground(t, desktop, title, ready.Window)

	native, ok := desktop.(NativeCapturer)
	if !ok {
		t.Fatal("Windows backend does not expose NativeCapturer")
	}
	displays, err := desktop.Displays(ctx)
	if err != nil || len(displays) != 1 {
		t.Fatalf("DXGI performance fixture requires exactly one display: %v / %d", err, len(displays))
	}
	display := displays[0].Bounds.rectangle()
	patch := ready.Region.rectangle()
	patchPoint := image.Pt(
		patch.Min.X+patch.Dx()/2-display.Min.X,
		patch.Min.Y+patch.Dy()/2-display.Min.Y,
	)

	handlesBefore := nativeWindowsHandleCount(t)
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	coldStarted := time.Now()
	cold, err := native.CaptureNative(ctx, &display)
	coldElapsed := time.Since(coldStarted)
	if err != nil || cold == nil || cold.Bounds().Size() != display.Size() {
		t.Fatalf("cold DXGI display capture failed: image=%v err=%v", cold, err)
	}
	checkFixtureColor(t, cold, patchPoint)

	// The fixture repaints only long enough to seed a real desktop-present
	// frame. After this pause the warm distribution measures session reuse and
	// unchanged-desktop last-frame semantics rather than synthetic repaint load.
	time.Sleep(900 * time.Millisecond)

	const warmups, samples = 5, 50
	fullSamples := make([]time.Duration, 0, samples)
	for i := 0; i < warmups+samples; i++ {
		started := time.Now()
		frame, err := native.CaptureNative(ctx, &display)
		elapsed := time.Since(started)
		if err != nil || frame == nil || frame.Bounds().Size() != display.Size() {
			t.Fatalf("warm DXGI display sample %d failed: image=%v err=%v", i, frame, err)
		}
		if i == 0 || i == warmups+samples-1 {
			checkFixtureColor(t, frame, patchPoint)
		}
		if i >= warmups {
			fullSamples = append(fullSamples, elapsed)
		}
	}

	window := ready.Window.rectangle()
	region := image.Rect(window.Min.X, window.Min.Y, window.Min.X+320, window.Min.Y+200)
	if !region.In(display) {
		t.Fatalf("benchmark region %v is outside display %v", region, display)
	}
	regionPatchPoint := image.Pt(
		patch.Min.X+patch.Dx()/2-region.Min.X,
		patch.Min.Y+patch.Dy()/2-region.Min.Y,
	)
	regionSamples := make([]time.Duration, 0, samples)
	for i := 0; i < warmups+samples; i++ {
		started := time.Now()
		frame, err := native.CaptureNative(ctx, &region)
		elapsed := time.Since(started)
		if err != nil || frame == nil || frame.Bounds().Size() != region.Size() {
			t.Fatalf("warm DXGI region sample %d failed: image=%v err=%v", i, frame, err)
		}
		if i == 0 || i == warmups+samples-1 {
			checkFixtureColor(t, frame, regionPatchPoint)
		}
		if i >= warmups {
			regionSamples = append(regionSamples, elapsed)
		}
	}

	// Stabilize Go/D3D runtime resources before taking the leak baseline.
	// This is separate from the latency distribution above.
	for i := 0; i < 100; i++ {
		frame, err := native.CaptureNative(ctx, &region)
		if err != nil || frame == nil || frame.Bounds().Size() != region.Size() {
			t.Fatalf("resource warmup capture %d failed: image=%v err=%v", i, frame, err)
		}
	}
	runtime.GC()
	time.Sleep(20 * time.Millisecond)
	handlesWarm := nativeWindowsHandleCount(t)
	var memWarm runtime.MemStats
	runtime.ReadMemStats(&memWarm)

	const soakCalls = 10000
	soakStarted := time.Now()
	failures := 0
	handleCheckpoints := map[int]uint32{}
	for i := 0; i < soakCalls; i++ {
		frame, err := native.CaptureNative(ctx, &region)
		if err != nil || frame == nil || frame.Bounds().Size() != region.Size() {
			failures++
			continue
		}
		if i%1000 == 0 {
			checkFixtureColor(t, frame, regionPatchPoint)
		}
		switch i + 1 {
		case 100, 1000, 5000, 10000:
			handleCheckpoints[i+1] = nativeWindowsHandleCount(t)
		}
	}
	soakElapsed := time.Since(soakStarted)

	fullP50, fullP95, fullP99 := nativePercentiles3(fullSamples)
	regionP50, regionP95, regionP99 := nativePercentiles3(regionSamples)
	handlesAfter := nativeWindowsHandleCount(t)
	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)
	resetDXGICaptureSessions()
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	handlesPostReset := nativeWindowsHandleCount(t)
	var memPostReset runtime.MemStats
	runtime.ReadMemStats(&memPostReset)

	evidence(t, "dxgi_capture_performance_soak", map[string]any{
		"backend":       "dxgi_desktop_duplication",
		"cold_us":       coldElapsed.Microseconds(),
		"display_width": display.Dx(), "display_height": display.Dy(),
		"warmups": warmups, "samples": samples,
		"full_p50_us": fullP50.Microseconds(), "full_p95_us": fullP95.Microseconds(), "full_p99_us": fullP99.Microseconds(),
		"region_width": region.Dx(), "region_height": region.Dy(),
		"region_p50_us": regionP50.Microseconds(), "region_p95_us": regionP95.Microseconds(), "region_p99_us": regionP99.Microseconds(),
		"soak_calls": soakCalls, "soak_failures": failures, "soak_total_ms": soakElapsed.Milliseconds(),
		"handles_before": handlesBefore, "handles_warm": handlesWarm, "handles_after": handlesAfter, "handles_post_reset": handlesPostReset,
		"handles_100": handleCheckpoints[100], "handles_1000": handleCheckpoints[1000], "handles_5000": handleCheckpoints[5000], "handles_10000": handleCheckpoints[10000],
		"heap_alloc_before": memBefore.HeapAlloc, "heap_alloc_warm": memWarm.HeapAlloc,
		"heap_alloc_after": memAfter.HeapAlloc, "heap_alloc_post_reset": memPostReset.HeapAlloc,
		"external_capture_processes": 0,
	})
	if failures != 0 {
		t.Fatalf("DXGI soak failures=%d/%d", failures, soakCalls)
	}
	if handlesAfter > handlesWarm+8 {
		t.Fatalf("DXGI handle count grew after warmup: warm=%d after_soak=%d", handlesWarm, handlesAfter)
	}
	t.Logf("DXGI cold=%s full p50=%s p95=%s p99=%s region p50=%s p95=%s p99=%s soak=%s handles=%d warm=%d after=%d reset=%d",
		coldElapsed, fullP50, fullP95, fullP99, regionP50, regionP95, regionP99, soakElapsed, handlesBefore, handlesWarm, handlesAfter, handlesPostReset)
}

func nativePercentiles3(samples []time.Duration) (time.Duration, time.Duration, time.Duration) {
	if len(samples) == 0 {
		return 0, 0, 0
	}
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	at := func(percent int) time.Duration {
		index := (percent*len(sorted)+99)/100 - 1
		if index < 0 {
			index = 0
		}
		if index >= len(sorted) {
			index = len(sorted) - 1
		}
		return sorted[index]
	}
	return at(50), at(95), at(99)
}

func nativePercentiles(samples []time.Duration) (time.Duration, time.Duration) {
	if len(samples) == 0 {
		return 0, 0
	}
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	return sorted[(50*len(sorted)+99)/100-1], sorted[(95*len(sorted)+99)/100-1]
}
