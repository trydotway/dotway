//go:build linux && !android

package computer

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestX11Performance(t *testing.T) {
	if os.Getenv("DOTWAY_TEST_X11_PERF") != "1" {
		t.Skip("set DOTWAY_TEST_X11_PERF=1 to measure protected X11 operations")
	}
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	fixtureWindow(t, x)
	var drain sync.WaitGroup
	defer drain.Wait()
	defer x.wire.Close()
	drain.Go(func() {
		for {
			event, _ := x.conn.WaitForEvent()
			if event == nil {
				return
			}
		}
	})
	desktop := New()
	region := image.Rect(21, 22, 341, 262)
	for _, measurement := range []struct {
		name string
		run  func() error
	}{
		{"capture_region_png", func() error {
			im, err := desktop.Capture(ctx, &region)
			if err != nil {
				return err
			}
			if im.Bounds().Size() != region.Size() {
				t.Fatalf("incorrect capture bounds %v", im.Bounds())
			}
			var encoded bytes.Buffer
			return png.Encode(&encoded, im)
		}},
		{"left_click", func() error {
			return desktop.Click(ctx, image.Pt(25, 25), "left", false)
		}},
		{"type_shifted_character", func() error {
			return desktop.Type(ctx, "A", 0)
		}},
		{"type_32_characters", func() error {
			return desktop.Type(ctx, "0123456789abcdefghijklmnopqrstuv", 0)
		}},
		{"active_window", func() error {
			win, err := desktop.ActiveWindow(ctx)
			if err == nil && win.Title != "Dotway synthetic fixture" {
				t.Fatalf("incorrect active window %+v", win)
			}
			return err
		}},
	} {
		t.Run(measurement.name, func(t *testing.T) {
			const warmups, count = 5, 50
			samples := make([]int64, 0, count)
			for i := range warmups + count {
				start := time.Now()
				if err := measurement.run(); err != nil {
					t.Fatal(err)
				}
				if i >= warmups {
					samples = append(samples, time.Since(start).Microseconds())
				}
			}
			sorted := slices.Clone(samples)
			slices.Sort(sorted)
			t.Logf("warmups=%d samples=%d p50_us=%d p95_us=%d raw_us=%v",
				warmups, count, sorted[(50*count+99)/100-1], sorted[(95*count+99)/100-1], samples)
		})
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "VmHWM:") || strings.HasPrefix(line, "VmRSS:") {
			t.Log(line)
		}
	}

}

func procStatusMetric(t testing.TB, name string) string {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return "unavailable"
	}
	prefix := name + ":"
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(line)
		}
	}
	return "unavailable"
}

func TestX11NativeCapturePerformance(t *testing.T) {
	if os.Getenv("DOTWAY_TEST_X11_PERF") != "1" {
		t.Skip("set DOTWAY_TEST_X11_PERF=1 to measure native X11 capture")
	}
	xvfbFixture(t)
	native, ok := New().(NativeCapturer)
	if !ok {
		t.Fatal("X11 backend does not expose NativeCapturer")
	}
	ctx := t.Context()
	region := image.Rect(0, 0, 320, 240)
	const warmups, count = 5, 50
	samples := make([]int64, 0, count)
	for i := 0; i < warmups+count; i++ {
		start := time.Now()
		img, err := native.CaptureNative(ctx, &region)
		if err != nil {
			t.Fatal(err)
		}
		if img == nil || img.Bounds().Dx() != region.Dx() || img.Bounds().Dy() != region.Dy() {
			t.Fatalf("native frame bounds=%v want=%v", img.Bounds(), region.Size())
		}
		if i >= warmups {
			samples = append(samples, time.Since(start).Microseconds())
		}
	}
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	t.Logf("backend=x11-native warmups=%d samples=%d p50_us=%d p95_us=%d min_us=%d max_us=%d rss=%s hwm=%s",
		warmups, count,
		sorted[(50*count+99)/100-1],
		sorted[(95*count+99)/100-1],
		sorted[0], sorted[len(sorted)-1],
		procStatusMetric(t, "VmRSS"), procStatusMetric(t, "VmHWM"))
}

func TestX11NativeCaptureSoak10000(t *testing.T) {
	if os.Getenv("DOTWAY_TEST_X11_SOAK") != "1" {
		t.Skip("set DOTWAY_TEST_X11_SOAK=1 to run the 10,000-call native X11 soak")
	}
	xvfbFixture(t)
	native, ok := New().(NativeCapturer)
	if !ok {
		t.Fatal("X11 backend does not expose NativeCapturer")
	}
	ctx := t.Context()
	region := image.Rect(0, 0, 16, 16)
	fdBefore, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	rssBefore := procStatusMetric(t, "VmRSS")
	hwmBefore := procStatusMetric(t, "VmHWM")
	start := time.Now()
	const calls = 10000
	failures := 0
	for i := 0; i < calls; i++ {
		img, err := native.CaptureNative(ctx, &region)
		if err != nil {
			failures++
			t.Fatalf("capture %d/%d: %v", i+1, calls, err)
		}
		if img == nil || img.Bounds().Dx() != region.Dx() || img.Bounds().Dy() != region.Dy() {
			t.Fatalf("capture %d/%d returned invalid bounds", i+1, calls)
		}
	}
	elapsed := time.Since(start)
	fdAfter, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	fdDelta := len(fdAfter) - len(fdBefore)
	if fdDelta > 2 {
		t.Fatalf("fd growth after soak: before=%d after=%d delta=%d", len(fdBefore), len(fdAfter), fdDelta)
	}
	t.Logf("backend=x11-native calls=%d failures=%d duration=%s avg_us=%d fd_before=%d fd_after=%d fd_delta=%d rss_before=%q rss_after=%q hwm_before=%q hwm_after=%q",
		calls, failures, elapsed, elapsed.Microseconds()/calls,
		len(fdBefore), len(fdAfter), fdDelta,
		rssBefore, procStatusMetric(t, "VmRSS"),
		hwmBefore, procStatusMetric(t, "VmHWM"))
}
