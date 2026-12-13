package computer

import (
	"image"
	"image/jpeg"
	"io"
	"os"
	"slices"
	"testing"
	"time"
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

func nativePercentiles(samples []time.Duration) (time.Duration, time.Duration) {
	if len(samples) == 0 {
		return 0, 0
	}
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	return sorted[(50*len(sorted)+99)/100-1], sorted[(95*len(sorted)+99)/100-1]
}
