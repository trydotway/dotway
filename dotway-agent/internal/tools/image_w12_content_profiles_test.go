package tools

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"os"
	"sort"
	"testing"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
	xwebp "golang.org/x/image/webp"
)

type w12ContentFixture struct {
	name     string
	source   image.Image
	textRect image.Rectangle // target-space rectangle at 1280x720
	markers  []w12MRMarker   // target-space marker cells
}

type w12MRMarker struct {
	rect image.Rectangle
	dark bool
}

func w12DrawText(im draw.Image, x, y int, lines []string, spacing int) {
	d := &font.Drawer{Dst: im, Src: image.Black, Face: basicfont.Face7x13, Dot: fixed.P(x, y)}
	for _, line := range lines {
		d.DrawString(line)
		d.Dot.Y += fixed.I(spacing)
	}
}

func w12AddMRMarkers(im *image.RGBA, origin image.Point) []w12MRMarker {
	// Source is 2560x1440 and benchmark target is 1280x720. Each marker is
	// drawn at 2x target coordinates so exact area downscale preserves the
	// intended black/white cell without relying on OCR.
	const cols, rows, targetCell = 12, 4, 5
	markers := make([]w12MRMarker, 0, cols*rows)
	targetOrigin := image.Pt(origin.X/2, origin.Y/2)
	targetBox := image.Rect(targetOrigin.X-5, targetOrigin.Y-5,
		targetOrigin.X+cols*targetCell+5, targetOrigin.Y+rows*targetCell+5)
	draw.Draw(im, image.Rect(targetBox.Min.X*2, targetBox.Min.Y*2, targetBox.Max.X*2, targetBox.Max.Y*2),
		&image.Uniform{C: color.White}, image.Point{}, draw.Src)
	for y := 0; y < rows; y++ {
		for x := 0; x < cols; x++ {
			// Deterministic balanced bit pattern with both isolated and repeated
			// runs. This is a codec survival proxy, not an LLM accuracy claim.
			dark := ((x*7 + y*5 + x*y) % 11) < 5
			r := image.Rect(targetOrigin.X+x*targetCell, targetOrigin.Y+y*targetCell,
				targetOrigin.X+(x+1)*targetCell, targetOrigin.Y+(y+1)*targetCell)
			c := color.White
			if dark {
				c = color.Black
			}
			draw.Draw(im, image.Rect(r.Min.X*2, r.Min.Y*2, r.Max.X*2, r.Max.Y*2),
				&image.Uniform{C: c}, image.Point{}, draw.Src)
			markers = append(markers, w12MRMarker{rect: r, dark: dark})
		}
	}
	return markers
}

func w12TextUIContentFixture() w12ContentFixture {
	im := toRGBA(w12UIFixture())
	markers := w12AddMRMarkers(im, image.Pt(2080, 1180))
	return w12ContentFixture{
		name: "text-ui", source: im,
		textRect: image.Rect(35, 190, 1000, 390), markers: markers,
	}
}

func w12DetailedContentFixture() w12ContentFixture {
	im := image.NewRGBA(image.Rect(0, 0, 2560, 1440))
	// Deterministic photo-like detail: smooth gradients plus bounded
	// high-frequency texture and small structures. No external asset is needed.
	var state uint32 = 0x91e10da5
	next := func() uint8 {
		state ^= state << 13
		state ^= state >> 17
		state ^= state << 5
		return uint8(state >> 24)
	}
	for y := 0; y < 1440; y++ {
		row := im.Pix[y*im.Stride:]
		for x := 0; x < 2560; x++ {
			n := int(next()) - 128
			r := 35 + x*170/2559 + y*22/1439 + n/5
			g := 55 + y*150/1439 + x*18/2559 + n/6
			b := 85 + (x+y)*95/(2559+1439) + n/4
			i := x * 4
			row[i] = uint8(max(0, min(255, r)))
			row[i+1] = uint8(max(0, min(255, g)))
			row[i+2] = uint8(max(0, min(255, b)))
			row[i+3] = 255
		}
	}
	// Add ordinary UI overlay so fidelity/MR is evaluated on the same detailed
	// frame rather than on an unrelated synthetic text-only image.
	draw.Draw(im, image.Rect(120, 140, 1500, 620), &image.Uniform{C: color.RGBA{250, 250, 250, 245}}, image.Point{}, draw.Src)
	w12DrawText(im, 170, 230, []string{
		"PHOTO DETAIL + UI OVERLAY",
		"Small controls: Edit Crop Save Cancel 0123456789",
		"Status: 72%  Zoom 100%  RGB  Display P3 -> sRGB",
		"Thin labels: Aa Bb Cc Dd |||| .... ----",
	}, 62)
	markers := w12AddMRMarkers(im, image.Pt(160, 1040))
	return w12ContentFixture{
		name: "high-detail", source: im,
		textRect: image.Rect(70, 70, 760, 330), markers: markers,
	}
}

func w12MixedDPIFixture() w12ContentFixture {
	im := image.NewRGBA(image.Rect(0, 0, 2560, 1440))
	draw.Draw(im, im.Bounds(), &image.Uniform{C: color.RGBA{R: 242, G: 244, B: 247, A: 255}}, image.Point{}, draw.Src)
	// Four panels emulate different UI density/DPI regimes on one display.
	panels := []image.Rectangle{
		image.Rect(60, 80, 1220, 660), image.Rect(1340, 80, 2500, 660),
		image.Rect(60, 780, 1220, 1360), image.Rect(1340, 780, 2500, 1360),
	}
	for i, p := range panels {
		draw.Draw(im, p, &image.Uniform{C: color.White}, image.Point{}, draw.Src)
		// One-pixel and two-pixel source strokes become subpixel/one-pixel
		// structures at the 1280 target and stress small-control readability.
		for x := p.Min.X + 28; x < p.Max.X-28; x += 17 + i*3 {
			im.SetRGBA(x, p.Min.Y+180, color.RGBA{35, 35, 35, 255})
			if i%2 == 1 {
				im.SetRGBA(x, p.Min.Y+181, color.RGBA{35, 35, 35, 255})
			}
		}
		w12DrawText(im, p.Min.X+36, p.Min.Y+70, []string{
			fmt.Sprintf("DPI PANEL %d  100%% 125%% 150%% 200%%", i+1),
			"File Edit View Search 1234567890",
			"Stop Save Cancel Apply Settings",
			"tiny: Il1 O0 rn m vv w .. -- ||",
		}, 38+i*4)
	}
	markers := w12AddMRMarkers(im, image.Pt(2050, 1120))
	return w12ContentFixture{
		name: "mixed-dpi-small-text", source: im,
		textRect: image.Rect(25, 25, 1230, 680), markers: markers,
	}
}

func w12ContentFixtures() []w12ContentFixture {
	return []w12ContentFixture{
		w12TextUIContentFixture(),
		w12DetailedContentFixture(),
		w12MixedDPIFixture(),
	}
}

func w12Decode(format string, raw []byte) (image.Image, error) {
	switch format {
	case "png":
		return png.Decode(bytes.NewReader(raw))
	case "jpeg":
		return jpeg.Decode(bytes.NewReader(raw))
	case "webp":
		return xwebp.Decode(bytes.NewReader(raw))
	default:
		return nil, fmt.Errorf("unsupported format %q", format)
	}
}

func w12MeanLuma(img image.Image, rect image.Rectangle) float64 {
	rect = rect.Intersect(img.Bounds())
	if rect.Empty() {
		return 0
	}
	var sum uint64
	var n uint64
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			sum += uint64((299*int(r>>8) + 587*int(g>>8) + 114*int(b>>8)) / 1000)
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return float64(sum) / float64(n)
}

func w12MRProxy(img image.Image, markers []w12MRMarker) float64 {
	if len(markers) == 0 {
		return 0
	}
	correct := 0
	for _, m := range markers {
		// Ignore a one-pixel target border where lossy ringing is most likely;
		// we care whether the marker remains classifiable, not bit-exact.
		r := m.rect.Inset(1)
		if r.Empty() {
			r = m.rect
		}
		dark := w12MeanLuma(img, r) < 128
		if dark == m.dark {
			correct++
		}
	}
	return float64(correct) / float64(len(markers))
}

type w12CodecResult struct {
	format        string
	quality       int
	bytes         int
	mae           float64
	edgeRetention float64
	mrProxy       float64
	p50, p95      time.Duration
}

func w12MeasureCodec(t testing.TB, fixture w12ContentFixture, format string, quality, runs int) w12CodecResult {
	t.Helper()
	dw, dh := targetSize(fixture.source.Bounds().Dx(), fixture.source.Bounds().Dy(), 1280)
	target := resizeArea(fixture.source, dw, dh)

	// One encode/decode produces fidelity and recognition metrics.
	raw, _, err := encodeDesktopImageContext(context.Background(), target, format, quality)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := w12Decode(format, raw)
	if err != nil {
		t.Fatal(err)
	}
	refEdge := edgeEnergy(target, fixture.textRect)
	edge := edgeEnergy(decoded, fixture.textRect)
	edgeRetention := 0.0
	if refEdge > 0 {
		edgeRetention = edge / refEdge
	}
	result := w12CodecResult{
		format: format, quality: quality, bytes: len(raw),
		mae: imageMAE(target, decoded), edgeRetention: edgeRetention,
		mrProxy: w12MRProxy(decoded, fixture.markers),
	}
	if runs <= 0 {
		return result
	}
	for range 3 {
		if _, _, err := encodeDesktopImageContext(context.Background(), target, format, quality); err != nil {
			t.Fatal(err)
		}
	}
	durations := make([]time.Duration, 0, runs)
	for range runs {
		start := time.Now()
		if _, _, err := encodeDesktopImageContext(context.Background(), target, format, quality); err != nil {
			t.Fatal(err)
		}
		durations = append(durations, time.Since(start))
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	result.p50 = durations[len(durations)/2]
	p95Index := (95*len(durations)+99)/100 - 1
	result.p95 = durations[min(len(durations)-1, p95Index)]
	return result
}

func TestW12ContentProfileFidelityMatrix(t *testing.T) {
	for _, fixture := range w12ContentFixtures() {
		t.Run(fixture.name, func(t *testing.T) {
			for _, tc := range []struct {
				format  string
				quality int
			}{
				{"png", 100}, {"jpeg", 80}, {"webp", 75},
			} {
				r := w12MeasureCodec(t, fixture, tc.format, tc.quality, 0)
				t.Logf("fixture=%s codec=%s q=%d bytes=%d MAE=%.2f edge=%.3f MR-proxy=%.3f",
					fixture.name, tc.format, tc.quality, r.bytes, r.mae, r.edgeRetention, r.mrProxy)
				if r.mrProxy < 0.95 {
					t.Fatalf("fixture=%s codec=%s marker-recognition proxy %.3f < 0.95", fixture.name, tc.format, r.mrProxy)
				}
				if tc.format != "png" && (r.mae > 22 || r.edgeRetention < 0.75) {
					t.Fatalf("fixture=%s codec=%s fidelity failed: MAE=%.2f edge=%.3f", fixture.name, tc.format, r.mae, r.edgeRetention)
				}
			}
		})
	}
}

func TestW12ContentProfileLatencyMatrix(t *testing.T) {
	if os.Getenv("DOTWAY_W12_CONTENT_BENCH") != "1" {
		t.Skip("set DOTWAY_W12_CONTENT_BENCH=1 for the Q26 content-profile latency matrix")
	}
	const runs = 40
	for _, fixture := range w12ContentFixtures() {
		t.Run(fixture.name, func(t *testing.T) {
			for _, tc := range []struct {
				format  string
				quality int
			}{
				{"png", 100}, {"jpeg", 80}, {"webp", 75},
			} {
				r := w12MeasureCodec(t, fixture, tc.format, tc.quality, runs)
				t.Logf("Q26_PROFILE fixture=%s codec=%s q=%d bytes=%d p50=%.3fms p95=%.3fms MAE=%.2f edge=%.3f MR-proxy=%.3f runs=%d",
					fixture.name, tc.format, tc.quality, r.bytes,
					float64(r.p50.Microseconds())/1000, float64(r.p95.Microseconds())/1000,
					r.mae, r.edgeRetention, r.mrProxy, runs)
			}
		})
	}
}

type w12ContentStats struct {
	flatRatio    float64
	textureScore float64
	colorScore   float64
}

func w12AnalyzeContent(img image.Image) w12ContentStats {
	rgba := toRGBA(img)
	b := rgba.Bounds()
	const step = 8
	var flat, pairs int
	var texture, colorTotal float64
	lumaAt := func(x, y int) int {
		i := y*rgba.Stride + x*4
		return (299*int(rgba.Pix[i]) + 587*int(rgba.Pix[i+1]) + 114*int(rgba.Pix[i+2])) / 1000
	}
	for y := b.Min.Y; y+step < b.Max.Y; y += step {
		for x := b.Min.X; x+step < b.Max.X; x += step {
			l := lumaAt(x, y)
			right := absInt(l - lumaAt(x+step, y))
			down := absInt(l - lumaAt(x, y+step))
			texture += float64(right + down)
			if right <= 4 {
				flat++
			}
			if down <= 4 {
				flat++
			}
			pairs += 2

			i := y*rgba.Stride + x*4
			r, g, bv := int(rgba.Pix[i]), int(rgba.Pix[i+1]), int(rgba.Pix[i+2])
			mx := max(r, max(g, bv))
			mn := min(r, min(g, bv))
			colorTotal += float64(mx - mn)
		}
	}
	if pairs == 0 {
		return w12ContentStats{}
	}
	return w12ContentStats{
		flatRatio:    float64(flat) / float64(pairs),
		textureScore: texture / float64(pairs),
		colorScore:   colorTotal / (float64(pairs) / 2),
	}
}

func TestW12ContentClassifierStats(t *testing.T) {
	for _, fixture := range w12ContentFixtures() {
		dw, dh := targetSize(fixture.source.Bounds().Dx(), fixture.source.Bounds().Dy(), 1280)
		target := resizeArea(fixture.source, dw, dh)
		stats := w12AnalyzeContent(target)
		t.Logf("fixture=%s flat_ratio=%.3f texture=%.2f color=%.2f", fixture.name, stats.flatRatio, stats.textureScore, stats.colorScore)
	}
}

type w12AutoPolicy struct {
	deadline   time.Duration
	byteBudget int
	lossless   bool
}

func w12ChooseCodecWithoutEncoding(stats w12ContentStats, policy w12AutoPolicy) (format string, quality int) {
	// This is a Q26 policy experiment, not a production default. It proves a
	// codec can be selected from already-resized pixels before any encoder is
	// called, avoiding dual-encode selection.
	if policy.lossless {
		return "png", 100
	}
	uiLike := stats.flatRatio >= 0.85
	if uiLike {
		// Both UI fixtures show PNG dominating pure-Go WebP in bytes, latency
		// and fidelity at 1280. JPEG is faster by only a few milliseconds but
		// several times larger and lossy.
		return "png", 100
	}
	// Detailed content is the only fixture where WebP materially wins bytes.
	// Prefer it only when a loose local-media deadline and a tight byte budget
	// make the latency trade worthwhile; otherwise JPEG80 is the fast path.
	if policy.byteBudget > 0 && policy.byteBudget <= 100_000 &&
		(policy.deadline == 0 || policy.deadline >= 450*time.Millisecond) {
		return "webp", 75
	}
	return "jpeg", 80
}

func TestW12SingleEncodePolicyExperiment(t *testing.T) {
	scenarios := []struct {
		name       string
		policy     w12AutoPolicy
		wantByName map[string]string
	}{
		{
			name:   "interactive-deadline",
			policy: w12AutoPolicy{deadline: 75 * time.Millisecond},
			wantByName: map[string]string{
				"text-ui": "png", "high-detail": "jpeg", "mixed-dpi-small-text": "png",
			},
		},
		{
			name:   "byte-priority-with-loose-deadline",
			policy: w12AutoPolicy{deadline: 500 * time.Millisecond, byteBudget: 100_000},
			wantByName: map[string]string{
				"text-ui": "png", "high-detail": "webp", "mixed-dpi-small-text": "png",
			},
		},
		{
			name:   "lossless-fidelity",
			policy: w12AutoPolicy{lossless: true},
			wantByName: map[string]string{
				"text-ui": "png", "high-detail": "png", "mixed-dpi-small-text": "png",
			},
		},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			for _, fixture := range w12ContentFixtures() {
				dw, dh := targetSize(fixture.source.Bounds().Dx(), fixture.source.Bounds().Dy(), 1280)
				target := resizeArea(fixture.source, dw, dh)
				stats := w12AnalyzeContent(target)
				format, quality := w12ChooseCodecWithoutEncoding(stats, scenario.policy)
				if format != scenario.wantByName[fixture.name] {
					t.Fatalf("fixture=%s selected=%s want=%s stats=%+v", fixture.name, format, scenario.wantByName[fixture.name], stats)
				}
				// Exactly one encoder invocation after selection.
				raw, _, err := encodeDesktopImageContext(t.Context(), target, format, quality)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("scenario=%s fixture=%s selected=%s q=%d bytes=%d flat=%.3f texture=%.2f",
					scenario.name, fixture.name, format, quality, len(raw), stats.flatRatio, stats.textureScore)
			}
		})
	}
}

func BenchmarkW12ContentClassifier1280(b *testing.B) {
	fixtures := w12ContentFixtures()
	targets := make([]image.Image, 0, len(fixtures))
	for _, fixture := range fixtures {
		dw, dh := targetSize(fixture.source.Bounds().Dx(), fixture.source.Bounds().Dy(), 1280)
		targets = append(targets, resizeArea(fixture.source, dw, dh))
	}
	for i, target := range targets {
		b.Run(fixtures[i].name, func(b *testing.B) {
			for range b.N {
				stats := w12AnalyzeContent(target)
				if stats.flatRatio == 0 {
					b.Fatal("empty content stats")
				}
			}
		})
	}
}
