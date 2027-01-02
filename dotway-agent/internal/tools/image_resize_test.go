package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"math/rand/v2"
	"runtime"
	"sync"
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

// referenceArea is the Spec009 generic path as it was before Spec012. New
// paths are compared with it, not with each other.
func referenceArea(in *image.RGBA, dw, dh int) *image.RGBA {
	type tap struct {
		index  int
		weight float32
	}
	taps := func(src, dst int) [][]tap {
		out := make([][]tap, dst)
		scale := float64(src) / float64(dst)
		for d := range dst {
			start, end := float64(d)*scale, float64(d+1)*scale
			for s := int(start); s < src && float64(s) < end; s++ {
				lo, hi := math.Max(start, float64(s)), math.Min(end, float64(s+1))
				if hi > lo {
					out[d] = append(out[d], tap{s, float32((hi - lo) / scale)})
				}
			}
		}
		return out
	}
	xTaps, yTaps := taps(in.Rect.Dx(), dw), taps(in.Rect.Dy(), dh)
	horizontal, accum := make([]float32, dw*3), make([]float32, dw*3)
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	lastRow := -1
	for y, rows := range yTaps {
		clear(accum)
		for _, t := range rows {
			if t.index != lastRow {
				row := in.Pix[t.index*in.Stride:]
				for x, cells := range xTaps {
					var r, g, b float32
					for _, c := range cells {
						p := row[c.index*4:]
						r += float32(p[0]) * c.weight
						g += float32(p[1]) * c.weight
						b += float32(p[2]) * c.weight
					}
					horizontal[x*3], horizontal[x*3+1], horizontal[x*3+2] = r, g, b
				}
				lastRow = t.index
			}
			for i, sample := range horizontal {
				accum[i] += sample * t.weight
			}
		}
		for x := range dw {
			i := y*out.Stride + x*4
			out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] = clampByte(accum[x*3]), clampByte(accum[x*3+1]), clampByte(accum[x*3+2]), 255
		}
	}
	return out
}

// referenceBox is the exact integer average, rounded half up. The float
// reference can land just below a half, so whole ratios are compared with this.
func referenceBox(in *image.RGBA, dw, dh int) *image.RGBA {
	kx, ky := in.Rect.Dx()/dw, in.Rect.Dy()/dh
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for i := range out.Pix {
		if i%4 == 3 {
			out.Pix[i] = 255
			continue
		}
		x, y, sum := i/4%dw, i/4/dw, 0
		for sy := range ky {
			for sx := range kx {
				sum += int(in.Pix[(y*ky+sy)*in.Stride+(x*kx+sx)*4+i%4])
			}
		}
		out.Pix[i] = uint8((2*sum + kx*ky) / (2 * kx * ky))
	}
	return out
}

func noiseImage(w, h int, seed uint64) *image.RGBA {
	rng := rand.New(rand.NewPCG(seed, 12))
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(im.Pix); i += 4 {
		v := rng.Uint32()
		im.Pix[i], im.Pix[i+1], im.Pix[i+2], im.Pix[i+3] = byte(v), byte(v>>8), byte(v>>16), 255
	}
	return im
}

// desktopFixture1x draws text rows, a title bar and a taskbar at 100% scale.
func desktopFixture1x(w, h int) *image.RGBA {
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	fillRect(im, im.Rect, color.RGBA{243, 243, 243, 255})
	fillRect(im, image.Rect(0, 0, w, 32), color.RGBA{0, 95, 184, 255})
	fillRect(im, image.Rect(0, h-48, w, h), color.RGBA{32, 32, 40, 255})
	for y := 60; y < h-60; y += 22 {
		for x := 30; x < w-200; x += 180 {
			drawLabel(im, x, y, fmt.Sprintf("row %04d value %d", y, (x+y)*7919%99991), color.Black)
		}
	}
	return im
}

func fillRect(im draw.Image, r image.Rectangle, c color.Color) {
	draw.Draw(im, r, &image.Uniform{C: c}, image.Point{}, draw.Src)
}

func drawLabel(im draw.Image, x, y int, text string, c color.Color) {
	(&font.Drawer{Dst: im, Src: &image.Uniform{C: c}, Face: basicfont.Face7x13, Dot: fixed.P(x, y)}).DrawString(text)
}

func maxChannelDelta(a, b *image.RGBA) int {
	worst := 0
	for i := range a.Pix {
		worst = max(worst, desktopAbsInt(int(a.Pix[i])-int(b.Pix[i])))
	}
	return worst
}

func TestSpec012ResizeMatchesTheReferenceAverage(t *testing.T) {
	for _, tc := range []struct{ sw, sh, dw, dh, tolerance int }{
		{2560, 1440, 1280, 720, 0},  // 2:1
		{3840, 2160, 1280, 720, 0},  // 3:1
		{5120, 2880, 1280, 720, 0},  // 4:1
		{600, 600, 200, 300, 0},     // 3:1 by 2:1
		{1920, 1080, 1280, 720, 1},  // 3:2
		{99, 60, 66, 40, 1},         // 3:2, below the parallel limit
		{3440, 1440, 1280, 536, 0},  // ultrawide
		{4480, 1440, 1280, 411, 0},  // two monitors
		{1366, 768, 1280, 720, 0},   // slightly over the edge
		{1080, 1920, 720, 1280, 1},  // portrait
		{2880, 1800, 1280, 800, 0},  // 9:4
		{641, 481, 128, 96, 0},      // odd sizes
		{1281, 3, 1280, 3, 0},       // one row range per worker
		{2000, 2000, 1280, 1280, 0}, // square
	} {
		for label, src := range map[string]*image.RGBA{"noise": noiseImage(tc.sw, tc.sh, uint64(tc.sw)), "desktop": desktopFixture1x(tc.sw, tc.sh)} {
			before := bytes.Clone(src.Pix)
			got, want := resizeArea(src, tc.dw, tc.dh), referenceArea(src, tc.dw, tc.dh)
			if tc.sw%tc.dw == 0 && tc.sh%tc.dh == 0 {
				want = referenceBox(src, tc.dw, tc.dh)
			}
			if got.Rect != want.Rect || got.Stride != want.Stride {
				t.Fatalf("%s %+v: bounds %v stride %d", label, tc, got.Rect, got.Stride)
			}
			delta := maxChannelDelta(got, want)
			if delta > tc.tolerance {
				t.Errorf("%s %dx%d to %dx%d differs by %d", label, tc.sw, tc.sh, tc.dw, tc.dh, delta)
			}
			if tc.tolerance > 0 {
				t.Logf("%s %dx%d to %dx%d: largest difference %d", label, tc.sw, tc.sh, tc.dw, tc.dh, delta)
			}
			if !bytes.Equal(before, src.Pix) {
				t.Fatal("resize changed its source")
			}
		}
	}
}

func TestSpec012ResizeDoesNotDependOnWorkers(t *testing.T) {
	for _, size := range [][4]int{{3840, 2160, 1280, 720}, {1920, 1080, 1280, 720}, {3440, 1440, 1280, 536}, {2560, 1440, 1280, 720}} {
		src := noiseImage(size[0], size[1], 7)
		var want []byte
		for _, procs := range []int{1, 2, 3, 8} {
			previous := runtime.GOMAXPROCS(procs)
			got := resizeArea(src, size[2], size[3])
			runtime.GOMAXPROCS(previous)
			if want == nil {
				want = got.Pix
			} else if !bytes.Equal(want, got.Pix) {
				t.Errorf("%v: %d workers changed the pixels", size, procs)
			}
		}
	}
}

// testing.AllocsPerRun would force one worker, so count with the most there are.
func TestSpec012ResizeAllocations(t *testing.T) {
	if raceEnabled {
		t.Skip("sync.Pool drops items at random under the race detector")
	}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(maxResizeWorkers))
	for _, size := range [][4]int{{1920, 1080, 1280, 720}, {1920, 1080, 1024, 576}, {3440, 1440, 1280, 536}} {
		src := desktopFixture1x(size[0], size[1])
		const runs = 20
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for range runs {
			resizeArea(src, size[2], size[3])
		}
		runtime.ReadMemStats(&after)
		got := (after.Mallocs - before.Mallocs) / runs
		t.Logf("%v: %d allocations", size, got)
		if got > 10 {
			t.Errorf("%v: %d allocations, want at most 10", size, got)
		}
	}
}

func TestSpec012PoolsHoldOnlyZeroes(t *testing.T) {
	img := noiseImage(320, 200, 3)
	pix := img.Pix
	releaseRGBA(img)
	if img.Pix != nil || !img.Rect.Empty() {
		t.Fatal("a released image is still readable")
	}
	if !allZero(pix) {
		t.Fatal("released pixels were not cleared")
	}
	next := newPooledRGBA(100, 100)
	if !allZero(next.Pix) || len(next.Pix) != 100*100*4 || next.Stride != 400 {
		t.Fatal("a pooled image must start like image.NewRGBA")
	}
	releaseRGBA(nil)

	buf := acquireEncodeBuffer()
	buf.WriteString("screenshot bytes")
	held := buf.Bytes()
	releaseEncodeBuffer(buf)
	if !allZero(held) {
		t.Fatal("released encoder output was not cleared")
	}
	scratch := acquireResizeScratch(8)
	rows := *scratch
	rows[3], rows[5] = 1, 2
	releaseResizeScratch(scratch)
	if rows[3] != 0 || rows[5] != 0 {
		t.Fatal("released resize rows were not cleared")
	}
}

func allZero(b []byte) bool { return len(bytes.Trim(b, "\x00")) == 0 }

// Encoded bytes and a frame built from them must not change when the pool is
// reused by later captures.
func TestSpec012PooledEncodingIsIsolated(t *testing.T) {
	const jobs = 8
	want := make([][]byte, jobs)
	source := make([]*image.RGBA, jobs)
	for i := range want {
		source[i] = noiseImage(200+i*8, 120, uint64(i))
		want[i], _, _ = encodeDesktopImage(source[i], []string{"png", "jpeg", "webp"}[i%3], 75)
	}
	var wg sync.WaitGroup
	for i := range want {
		wg.Go(func() {
			for range 10 {
				small := resizeArea(source[i], 100, 60)
				got, _, err := encodeDesktopImage(source[i], []string{"png", "jpeg", "webp"}[i%3], 75)
				releaseRGBA(small)
				if err != nil || !bytes.Equal(got, want[i]) {
					t.Errorf("job %d: output changed, %v", i, err)
				}
			}
		})
	}
	wg.Wait()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if raw, _, err := encodeDesktopImageContext(canceled, source[2], "webp", 75); err == nil || raw != nil {
		t.Fatal("a cancelled encode returned bytes")
	}
}

// profileDigests were recorded at 8a70aeb, before the resize and buffer work.
// WebP75 at 1280 px is the owner's default (OD-012-01), except for desktop_use,
// which answers in JPEG since OD-014-02 and is asked for WebP here.
var profileDigests = map[string]string{
	"1920x1080": "156172 63d8d416934a1f3d",
	"2560x1440": "183322 e21d3dd9da1bde56",
	"3840x2160": "227072 df354082bcf05da0",
	"3440x1440": "148008 eb5a279000db4e13",
	"4480x1440": "125510 2b4e2d3bd55cc618",
}

type profileBackend struct {
	w12WatchBackend
	screen *image.RGBA
}

func (b *profileBackend) Capture(context.Context, *image.Rectangle) (image.Image, error) {
	b.captures.Add(1)
	return b.screen, nil
}

func (b *profileBackend) ActiveWindow(context.Context) (computer.Window, error) {
	return computer.Window{Title: "fixture", WindowID: "w", ScopeID: "s", Bounds: computer.BoundsOf(b.screen.Rect), Controllable: true}, nil
}

func (b *profileBackend) Displays(context.Context) ([]computer.Display, error) {
	return []computer.Display{{ID: "fixture", Primary: true, Bounds: computer.BoundsOf(b.screen.Rect)}}, nil
}

// A caller that names no format, size or quality gets WebP75 at 1280 px from the
// screen tools, and desktop_use gives the same picture when asked for WebP, byte
// for byte the same as before Spec012.
func TestSpec012DefaultProfileBytesAreUnchanged(t *testing.T) {
	digest := func(raw []byte) string {
		sum := sha256.Sum256(raw)
		return fmt.Sprintf("%d %s", len(raw), hex.EncodeToString(sum[:8]))
	}
	for _, size := range [][2]int{{1920, 1080}, {2560, 1440}, {3840, 2160}, {3440, 1440}, {4480, 1440}} {
		key := fmt.Sprintf("%dx%d", size[0], size[1])
		backend := &profileBackend{screen: desktopFixture1x(size[0], size[1])}
		before := bytes.Clone(backend.screen.Pix)
		want := profileDigests[key]
		if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" && key == "3440x1440" {
			// The WebP encoder can produce different bytes on ARM64. Compare
			// all capture paths with the pre-Spec012 area reference on this
			// architecture instead of accepting an unrelated golden hash.
			ref := referenceArea(backend.screen, 1280, 536)
			raw, mime, err := encodeDesktopImage(ref, "webp", 75)
			if err != nil || mime != "image/webp" {
				t.Fatalf("baseline WebP: %s, %v", mime, err)
			}
			want = digest(raw)
		}
		v := &visionRuntime{backend: backend, calls: make(chan struct{}, 1), watches: make(map[desktopActor]*desktopWatch)}
		ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{
			DeviceID: "fixture-device", Actor: "fixture-owner", ComputerUse: true, SessionDone: make(chan struct{}),
		})
		for tool, call := range map[string]func() (any, error){
			"screen_capture": func() (any, error) { return v.screenCapture(ctx, nil) },
			"desktop_use": func() (any, error) {
				return v.desktopUse(ctx, v2Args(map[string]any{"type": "observe", "mode": "full", "format": "webp"}))
			},
			"screen_watch_changes": func() (any, error) {
				return v.screenWatchChanges(ctx, map[string]any{"enabled": true, "interval_ms": 3000})
			},
		} {
			result, err := call()
			if err != nil {
				t.Fatalf("%s: %v", tool, err)
			}
			mime, data := "", ""
			if tool == "screen_watch_changes" {
				owner, _ := desktopScope(ctx)
				v.watchMu.Lock()
				mime, data = v.watches[owner].frame.mime, v.watches[owner].frame.data
				v.watchMu.Unlock()
			} else {
				for _, block := range result.(map[string]any)["content"].([]any) {
					if m := block.(map[string]any); m["type"] == "image" {
						mime, data = m["mimeType"].(string), m["data"].(string)
					}
				}
			}
			raw, err := base64.StdEncoding.DecodeString(data)
			if err != nil || mime != "image/webp" {
				t.Fatalf("%s %s: mime %q, %v, %v", tool, key, mime, err, result.(map[string]any)["structuredContent"])
			}
			if got := digest(raw); got != want {
				t.Errorf("%s %s: %s, want %s", tool, key, got, want)
			}
		}
		if _, err := v.screenWatchChanges(ctx, map[string]any{"enabled": false}); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, backend.screen.Pix) {
			t.Fatal("a capture changed the backend's frame")
		}
	}
}

func BenchmarkSpec012Resize(b *testing.B) {
	for _, size := range [][4]int{{1920, 1080, 1280, 720}, {2560, 1440, 1280, 720}, {3840, 2160, 1280, 720}, {3440, 1440, 1280, 536}, {4480, 1440, 1280, 411}} {
		src := desktopFixture1x(size[0], size[1])
		b.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				resizeArea(src, size[2], size[3])
			}
		})
	}
}
