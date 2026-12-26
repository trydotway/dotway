package tools

import (
	"context"
	"errors"
	"image"
	"image/color"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

type autoDeniedScopedFixture struct {
	*scopedFixture
}

func (*autoDeniedScopedFixture) CheckCaptureSession(context.Context) error {
	return computer.ErrUnavailable
}

func TestW12AutoCodecDefaultsAndExplicitFormatsStayStable(t *testing.T) {
	def, err := parseScreenCaptureOptions(nil)
	if err != nil {
		t.Fatal(err)
	}
	if def.format != "webp" || def.quality != 75 || def.maxEdge != 1280 {
		t.Fatalf("default drifted: %+v", def)
	}
	for _, format := range []string{"png", "jpeg", "webp"} {
		opts, err := parseScreenCaptureOptions(map[string]any{"format": format})
		if err != nil {
			t.Fatalf("explicit %s rejected: %v", format, err)
		}
		if opts.format != format {
			t.Fatalf("explicit format changed: got=%s want=%s", opts.format, format)
		}
	}
	if _, err := parseScreenCaptureOptions(map[string]any{"format": "webp", "deadline_ms": 75}); err == nil {
		t.Fatal("auto-only hint accepted for explicit format")
	}
	if opts, err := parseScreenCaptureOptions(map[string]any{"format": "auto", "quality": 75}); err != nil || opts.format != "auto" {
		t.Fatalf("schema-default quality must remain compatible with auto: opts=%+v err=%v", opts, err)
	}
}

func TestW12AutoCodecPolicyIsDeterministic(t *testing.T) {
	fixtures := map[string]image.Image{}
	for _, fixture := range w12ContentFixtures() {
		dw, dh := targetSize(fixture.source.Bounds().Dx(), fixture.source.Bounds().Dy(), 1280)
		fixtures[fixture.name] = resizeArea(fixture.source, dw, dh)
	}
	cases := []struct {
		name   string
		img    image.Image
		policy desktopAutoPolicy
		format string
		reason string
	}{
		{"text-ui-balanced", fixtures["text-ui"], desktopAutoPolicy{Deadline: 75 * time.Millisecond, Readability: "balanced"}, "png", "ui_flatness"},
		{"detail-interactive", fixtures["high-detail"], desktopAutoPolicy{Deadline: 75 * time.Millisecond, Readability: "balanced"}, "jpeg", "detail_latency_priority"},
		{"detail-byte-priority", fixtures["high-detail"], desktopAutoPolicy{Deadline: 500 * time.Millisecond, TargetBytes: 100_000, Readability: "balanced"}, "webp", "detail_byte_priority"},
		{"detail-lossless", fixtures["high-detail"], desktopAutoPolicy{Readability: "lossless"}, "png", "lossless_readability"},
		{"detail-text-priority", fixtures["high-detail"], desktopAutoPolicy{Readability: "text"}, "png", "text_readability"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first, err := resolveDesktopCodec(tc.img, "auto", 75, tc.policy)
			if err != nil {
				t.Fatal(err)
			}
			if first.Format != tc.format || first.Reason != tc.reason {
				t.Fatalf("selection=%+v want format=%s reason=%s", first, tc.format, tc.reason)
			}
			for i := 0; i < 20; i++ {
				next, err := resolveDesktopCodec(tc.img, "auto", 75, tc.policy)
				if err != nil {
					t.Fatal(err)
				}
				if next.profileKey() != first.profileKey() {
					t.Fatalf("unstable selection: first=%+v next=%+v", first, next)
				}
			}
		})
	}
}

func TestW12AutoCodecInvokesExactlyOneEncoder(t *testing.T) {
	fixture := w12DetailedContentFixture()
	dw, dh := targetSize(fixture.source.Bounds().Dx(), fixture.source.Bounds().Dy(), 1280)
	img := resizeArea(fixture.source, dw, dh)
	selection, err := resolveDesktopCodec(img, "auto", 75, desktopAutoPolicy{
		Deadline: 75 * time.Millisecond, Readability: "balanced",
	})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	var gotFormat string
	encoder := func(_ context.Context, _ image.Image, format string, quality int) ([]byte, string, error) {
		calls++
		gotFormat = format
		if format != "jpeg" || quality != 80 {
			t.Fatalf("encoder got format=%s quality=%d", format, quality)
		}
		return []byte{1, 2, 3}, "image/jpeg", nil
	}
	raw, mime, err := encodeDesktopImageResolved(t.Context(), img, selection, encoder)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || gotFormat != "jpeg" || mime != "image/jpeg" || len(raw) != 3 {
		t.Fatalf("dual/wrong encode calls=%d format=%s mime=%s bytes=%d", calls, gotFormat, mime, len(raw))
	}
}

func TestW12AutoCodecRunsAfterConsentAndScopedMasking(t *testing.T) {
	// First prove session/consent denial stops the scoped capture before any
	// pixels reach resize/classification.
	deniedV, deniedBase, deniedGrants := newScopedFixture()
	deniedGrants.granted[deniedBase.window.ScopeID] = true
	deniedV.backend = &autoDeniedScopedFixture{scopedFixture: deniedBase}
	if _, err := deniedV.screenCaptureRegion(t.Context(), map[string]any{
		"x": 0, "y": 0, "width": 640, "height": 360, "format": "auto", "deadline_ms": 75,
	}); !errors.Is(err, computer.ErrUnavailable) || deniedBase.masked != 0 {
		t.Fatalf("capture/classifier crossed consent failure: masked=%d err=%v", deniedBase.masked, err)
	}

	// Then prove the classifier sees the scoped backend's already-masked pixels.
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	f.window.Bounds = computer.Bounds{X: 0, Y: 0, Width: 640, Height: 360}
	f.displays = []computer.Display{{ID: "fixture", Bounds: f.window.Bounds}}
	f.frames = func(_ int) image.Image {
		// Deliberately flat UI-like authorized output. The classifier must
		// choose PNG after CaptureScoped has applied the allow callback.
		img := image.NewRGBA(image.Rect(0, 0, 640, 360))
		for y := 0; y < 360; y++ {
			for x := 0; x < 640; x++ {
				img.SetRGBA(x, y, color.RGBA{R: 248, G: 248, B: 248, A: 255})
			}
		}
		return img
	}
	result, err := v.screenCaptureRegion(t.Context(), map[string]any{
		"x": 0, "y": 0, "width": 640, "height": 360,
		"format": "auto", "deadline_ms": 75, "readability": "balanced",
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.masked != 1 {
		t.Fatalf("scoped mask path count=%d want=1", f.masked)
	}
	meta := result.(map[string]any)["structuredContent"].(map[string]any)
	selection := meta["codec_selection"].(map[string]any)
	if selection["requested_format"] != "auto" || selection["selected_format"] != "png" ||
		selection["reason"] != "ui_flatness" {
		t.Fatalf("selection did not use masked frame: %+v", selection)
	}
}

// The catalog offers the auto hints for the final observation as well.
func TestFinalObservationAcceptsAutoHints(t *testing.T) {
	v, f, g := newScopedFixture()
	g.granted[f.window.ScopeID] = true
	args := v2Args(map[string]any{"type": "key", "keys": "enter"})
	args["observe"] = map[string]any{"mode": "window", "format": "auto", "readability": "text", "deadline_ms": 75, "target_bytes": 65536}
	if _, _, err := parseDesktopUseV2(v, args); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"type", "scope_id", "quality"} {
		args["observe"] = map[string]any{"mode": "window", field: "x"}
		if _, _, err := parseDesktopUseV2(v, args); err == nil {
			t.Fatalf("observe field %q accepted", field)
		}
	}
}

func TestW12DesktopUseAutoObserve(t *testing.T) {
	v, f, g := newScopedFixture()
	g.granted[f.window.ScopeID] = true
	f.frames = func(_ int) image.Image {
		return w12DetailedContentFixture().source
	}
	args := v2Args(map[string]any{
		"type": "observe", "mode": "window", "format": "auto",
		"deadline_ms": 75, "readability": "balanced",
	})
	response, state, _ := runV2(t, v, args)
	if response["isError"] == true {
		t.Fatalf("auto observe failed: %#v", state)
	}
	observation, ok := state["observation"].(map[string]any)
	if !ok {
		t.Fatalf("missing observation: %#v", state)
	}
	selection, ok := observation["codec_selection"].(map[string]any)
	if !ok || selection["requested_format"] != "auto" || selection["selected_format"] == "" {
		t.Fatalf("missing auto codec metadata: %#v", observation)
	}
	if strings.TrimSpace(observation["mime"].(string)) == "" {
		t.Fatalf("missing actual MIME: %#v", observation)
	}
}

func w12AutoMeasureEncode(t testing.TB, img image.Image, format string, quality, runs int) (p50, p95 time.Duration, size int) {
	t.Helper()
	if runs < 3 {
		runs = 3
	}
	for i := 0; i < 3; i++ {
		raw, _, err := encodeDesktopImageContext(context.Background(), img, format, quality)
		if err != nil {
			t.Fatal(err)
		}
		size = len(raw)
	}
	samples := make([]time.Duration, 0, runs)
	for i := 0; i < runs; i++ {
		start := time.Now()
		raw, _, err := encodeDesktopImageContext(context.Background(), img, format, quality)
		if err != nil {
			t.Fatal(err)
		}
		samples = append(samples, time.Since(start))
		size = len(raw)
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	p50 = samples[len(samples)/2]
	p95 = samples[min(len(samples)-1, (95*len(samples)+99)/100-1)]
	return
}

func TestW12AutoCodecMeasuredLocalGain(t *testing.T) {
	if os.Getenv("DOTWAY_W12_AUTO_BENCH") != "1" {
		t.Skip("set DOTWAY_W12_AUTO_BENCH=1 to measure local auto-vs-default codec gain")
	}
	const runs = 30
	for _, fixture := range w12ContentFixtures() {
		t.Run(fixture.name, func(t *testing.T) {
			dw, dh := targetSize(fixture.source.Bounds().Dx(), fixture.source.Bounds().Dy(), 1280)
			img := resizeArea(fixture.source, dw, dh)
			selection, err := resolveDesktopCodec(img, "auto", 75, desktopAutoPolicy{
				Deadline: 75 * time.Millisecond, Readability: "balanced",
			})
			if err != nil {
				t.Fatal(err)
			}
			auto50, auto95, autoBytes := w12AutoMeasureEncode(t, img, selection.Format, selection.Quality, runs)
			webp50, webp95, webpBytes := w12AutoMeasureEncode(t, img, "webp", 75, runs)
			t.Logf("AUTO_GAIN fixture=%s selected=%s q=%d reason=%s auto_bytes=%d default_webp_bytes=%d auto_p50=%.3fms auto_p95=%.3fms webp_p50=%.3fms webp_p95=%.3fms runs=%d",
				fixture.name, selection.Format, selection.Quality, selection.Reason,
				autoBytes, webpBytes,
				float64(auto50.Microseconds())/1000, float64(auto95.Microseconds())/1000,
				float64(webp50.Microseconds())/1000, float64(webp95.Microseconds())/1000, runs)
			// The opt-in interactive policy is justified only if it materially
			// improves local encode p95 over the unchanged default WebP75.
			if auto95*2 >= webp95 {
				t.Fatalf("format:auto did not cut local encode p95 by at least 50%%: auto=%v webp=%v", auto95, webp95)
			}
			if fixture.name != "high-detail" && autoBytes > webpBytes {
				t.Fatalf("UI auto codec increased bytes: auto=%d webp=%d", autoBytes, webpBytes)
			}
		})
	}
}
