package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"dotway.dev/agent/internal/computer"
)

// The six fixed Spec012 workflows (T012-003). They replay the calls a client
// makes today against a synthetic 1920x1080 desktop, so the same file runs on
// any commit and T012-032 can compare. Together with race_*_test.go the file
// also builds at 8a70aeb, which is where the recorded baseline comes from.
//
// The plain test checks calls, images and visual tokens. For timings:
//
//	DOTWAY_SPEC012_WORKFLOWS=/path/out.json go test -run TestSpec012Workflows .

type workflowApp struct {
	*scopedFixture
	screen *image.RGBA
	effect func(*image.RGBA) // applied by the next input event
}

func (a *workflowApp) pixels(rect image.Rectangle) image.Image {
	out := image.NewRGBA(image.Rectangle{Max: rect.Size()})
	draw.Draw(out, out.Rect, a.screen, rect.Min, draw.Src)
	return out
}

func (a *workflowApp) Capture(_ context.Context, region *image.Rectangle) (image.Image, error) {
	if region == nil {
		return a.pixels(a.screen.Rect), nil
	}
	return a.pixels(*region), nil
}

func (a *workflowApp) CaptureNative(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	return a.Capture(ctx, region)
}

func (a *workflowApp) CaptureScoped(_ context.Context, rect image.Rectangle, _ func(computer.Window) bool) (image.Image, error) {
	return a.pixels(rect), nil
}

func (a *workflowApp) input() error {
	if a.effect != nil {
		a.effect(a.screen)
		a.effect = nil
	}
	return nil
}

func (a *workflowApp) Click(context.Context, image.Point, string, bool) error { return a.input() }
func (a *workflowApp) Type(context.Context, string, time.Duration) error      { return a.input() }
func (a *workflowApp) Key(context.Context, computer.KeyChord) error           { return a.input() }

type workflowResult struct {
	Workflow     string  `json:"workflow"`
	Calls        int     `json:"calls"`
	Images       int     `json:"images"`
	VisualTokens int     `json:"visual_tokens"`
	TextBytes    int     `json:"text_bytes"`
	ImageBytes   int     `json:"image_bytes"`
	CallMS       float64 `json:"call_ms_p50"`
	CaptureMS    float64 `json:"capture_ms_p50"`
	ResizeMS     float64 `json:"resize_ms_p50"`
	CompareMS    float64 `json:"compare_ms_p50"`
	EncodeMS     float64 `json:"encode_ms_p50"`
	TransportMS  float64 `json:"transport_encoding_ms_p50"`

	call, capture, resize, compare, encode, transport []float64
}

type workflowRun struct {
	t      *testing.T
	v      *visionRuntime
	app    *workflowApp
	timed  bool
	result *workflowResult
}

func workflowP50(samples []float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	return float64(int(sorted[len(sorted)/2]*100)) / 100
}

func (r *workflowRun) record(started time.Time, result any, err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
	res := r.result
	res.call = append(res.call, float64(time.Since(started).Microseconds())/1000)
	res.Calls++
	response := result.(map[string]any)
	if response["isError"] == true {
		r.t.Fatalf("%s: %v", res.Workflow, response["structuredContent"])
	}
	text := map[string]any{"structuredContent": response["structuredContent"]}
	var blocks []any
	for _, block := range response["content"].([]any) {
		m := block.(map[string]any)
		if m["type"] != "image" {
			blocks = append(blocks, m)
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(m["data"].(string))
		if err != nil {
			r.t.Fatal(err)
		}
		frame, err := w12Decode(strings.TrimPrefix(m["mimeType"].(string), "image/"), raw)
		if err != nil {
			r.t.Fatal(err)
		}
		size := frame.Bounds()
		res.Images++
		res.ImageBytes += len(raw)
		res.VisualTokens += ((size.Dx() + 27) / 28) * ((size.Dy() + 27) / 28)
	}
	text["content"] = blocks
	encoded, err := json.Marshal(text)
	if err != nil {
		r.t.Fatal(err)
	}
	res.TextBytes += len(encoded)
}

// stages times the parts of one observation on the frame that was just sent.
func (r *workflowRun) stages(rect image.Rectangle) {
	if !r.timed {
		return
	}
	res, mark := r.result, time.Now()
	lap := func(to *[]float64) {
		*to = append(*to, float64(time.Since(mark).Microseconds())/1000)
		mark = time.Now()
	}
	source := r.app.pixels(rect)
	lap(&res.capture)
	w, h := targetSize(rect.Dx(), rect.Dy(), v2DefaultMaxEdge)
	small := resizeArea(source, w, h)
	lap(&res.resize)
	_ = fingerprintDesktopImage(small)
	lap(&res.compare)
	raw, _, err := encodeDesktopImage(small, v2DefaultFormat, 80)
	if err != nil {
		r.t.Fatal(err)
	}
	lap(&res.encode)
	if _, err := json.Marshal(base64.StdEncoding.EncodeToString(raw)); err != nil {
		r.t.Fatal(err)
	}
	lap(&res.transport)
}

// act sends one desktop_use call whose first input applies effect, followed by
// one final window observation.
func (r *workflowRun) act(effect func(*image.RGBA), actions ...any) {
	r.t.Helper()
	r.app.effect = effect
	args := v2Args(actions...)
	args["observe"] = map[string]any{"mode": "window"}
	started := time.Now()
	result, err := r.v.desktopUse(r.t.Context(), args)
	r.record(started, result, err)
	r.sent(workflowWindow)
}

// workflowObserver, when set, sees the screen behind every image sent.
var workflowObserver func(workflow string, screen *image.RGBA, rect image.Rectangle)

func (r *workflowRun) sent(rect image.Rectangle) {
	if workflowObserver != nil {
		workflowObserver(r.result.Workflow, r.app.screen, rect)
	}
	r.stages(rect)
}

func (r *workflowRun) observe() { r.act(nil, map[string]any{"type": "observe", "mode": "none"}) }

func (r *workflowRun) capture() {
	r.t.Helper()
	started := time.Now()
	result, err := r.v.screenCapture(r.t.Context(), nil)
	r.record(started, result, err)
	r.sent(r.app.screen.Rect)
}

var workflowWindow = image.Rect(0, 0, 1920, 1032)

func workflowText(im draw.Image, x, y int, text string, c color.Color) {
	(&font.Drawer{Dst: im, Src: &image.Uniform{C: c}, Face: basicfont.Face7x13, Dot: fixed.P(x, y)}).DrawString(text)
}

func workflowFill(im draw.Image, x, y, w, h int, c color.Color) {
	draw.Draw(im, image.Rect(x, y, x+w, y+h), &image.Uniform{C: c}, image.Point{}, draw.Src)
}

func workflowScreen(title string) *image.RGBA {
	im := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	workflowFill(im, 0, 0, 1920, 1080, color.RGBA{250, 250, 250, 255})
	workflowFill(im, 0, 0, 1920, 32, color.RGBA{0, 95, 184, 255})
	workflowText(im, 12, 21, title, color.White)
	workflowFill(im, 0, 1032, 1920, 48, color.RGBA{32, 32, 40, 255})
	workflowText(im, 1850, 1060, "10:41", color.White)
	return im
}

func workflowClick(x, y int) map[string]any { return map[string]any{"type": "click", "x": x, "y": y} }

var workflows = []struct {
	name string
	run  func(*workflowRun)
}{
	// Observe, fill five fields in one call, submit, read the result.
	{"form-entry", func(r *workflowRun) {
		for i := range 5 {
			workflowText(r.app.screen, 200, 200+i*60, fmt.Sprintf("Field %d", i+1), color.Black)
			workflowFill(r.app.screen, 320, 182+i*60, 400, 28, color.RGBA{225, 225, 225, 255})
		}
		r.observe()
		actions := []any{workflowClick(400, 190)}
		for i := range 5 {
			actions = append(actions, map[string]any{"type": "type", "text": fmt.Sprintf("value %d", i)}, map[string]any{"type": "key", "keys": "tab"})
		}
		r.act(func(im *image.RGBA) {
			for i := range 5 {
				workflowText(im, 330, 200+i*60, fmt.Sprintf("value %d", i), color.Black)
			}
		}, actions...)
		r.act(func(im *image.RGBA) {
			workflowFill(im, 320, 500, 400, 36, color.RGBA{16, 124, 16, 255})
			workflowText(im, 330, 522, "Saved", color.White)
		}, map[string]any{"type": "key", "keys": "enter"})
	}},
	// Tick eight boxes, one call each, looking after every one.
	{"checkbox-list", func(r *workflowRun) {
		for i := range 8 {
			workflowFill(r.app.screen, 300, 200+i*40, 14, 14, color.Black)
			workflowFill(r.app.screen, 301, 201+i*40, 12, 12, color.White)
			workflowText(r.app.screen, 330, 212+i*40, fmt.Sprintf("Option %d", i+1), color.Black)
		}
		r.observe()
		for i := range 8 {
			r.act(func(im *image.RGBA) { workflowFill(im, 303, 203+i*40, 8, 8, color.RGBA{0, 95, 184, 255}) }, workflowClick(306, 206+i*40))
		}
	}},
	// Open a dialog, confirm it, see the page again.
	{"dialog", func(r *workflowRun) {
		workflowText(r.app.screen, 300, 300, "report-final.docx", color.Black)
		r.observe()
		before := slices.Clone(r.app.screen.Pix)
		r.act(func(im *image.RGBA) {
			workflowFill(im, 660, 380, 600, 280, color.RGBA{230, 230, 235, 255})
			workflowText(im, 700, 440, "Delete report-final.docx?", color.Black)
			workflowFill(im, 1000, 590, 100, 32, color.RGBA{0, 95, 184, 255})
		}, map[string]any{"type": "key", "keys": "delete"})
		r.act(func(im *image.RGBA) {
			copy(im.Pix, before)
			workflowFill(im, 290, 285, 200, 25, color.RGBA{250, 250, 250, 255})
		}, workflowClick(1050, 605))
	}},
	// Follow a link and look five times until the page has loaded.
	{"slow-page", func(r *workflowRun) {
		workflowText(r.app.screen, 300, 300, "Open the report", color.RGBA{0, 95, 184, 255})
		r.observe()
		spinner := func(step int) func(*image.RGBA) {
			return func(im *image.RGBA) {
				workflowFill(im, 940, 500, 40, 40, color.RGBA{250, 250, 250, 255})
				workflowFill(im, 944+step%2*16, 504+step/2%2*16, 12, 12, color.RGBA{0, 95, 184, 255})
			}
		}
		r.act(func(im *image.RGBA) {
			workflowFill(im, 0, 32, 1920, 1000, color.RGBA{250, 250, 250, 255})
			spinner(0)(im)
		}, workflowClick(340, 296))
		for i := 1; i < 5; i++ {
			spinner(i)(r.app.screen)
			r.observe()
		}
		for y := 80; y < 1000; y += 24 {
			workflowText(r.app.screen, 200, y, fmt.Sprintf("Loaded paragraph %d of the report with some ordinary text", y), color.Black)
		}
		r.observe()
	}},
	// Read a long list, one page per call.
	{"scrolling", func(r *workflowRun) {
		page := func(n int) func(*image.RGBA) {
			return func(im *image.RGBA) {
				workflowFill(im, 0, 32, 1920, 1000, color.RGBA{250, 250, 250, 255})
				for y := range 40 {
					workflowText(im, 200, 60+y*24, fmt.Sprintf("Row %04d  customer %d  amount %d", n*40+y, (n*40+y)*7919%997, (n*40+y)*104729%9973), color.Black)
				}
			}
		}
		page(0)(r.app.screen)
		r.observe()
		for i := 1; i <= 6; i++ {
			r.act(page(i), map[string]any{"type": "key", "keys": "pagedown"})
		}
	}},
	// Watch an idle desktop with screen_capture; only the taskbar clock moves.
	{"idle-screen", func(r *workflowRun) {
		for y := 80; y < 1000; y += 24 {
			workflowText(r.app.screen, 200, y, fmt.Sprintf("Build log line %d", y), color.Black)
		}
		for i := range 10 {
			workflowFill(r.app.screen, 1840, 1045, 70, 22, color.RGBA{32, 32, 40, 255})
			workflowText(r.app.screen, 1850, 1060, fmt.Sprintf("10:%d", 41+i/3), color.White)
			r.capture()
		}
	}},
}

func runWorkflows(t *testing.T, rounds int, timed bool) []*workflowResult {
	var results []*workflowResult
	for _, workflow := range workflows {
		total := &workflowResult{Workflow: workflow.name}
		for range rounds {
			v, f, grants := newScopedFixture()
			app := &workflowApp{scopedFixture: f, screen: workflowScreen(workflow.name)}
			f.window.Bounds = computer.BoundsOf(workflowWindow)
			f.hit = f.window
			f.displays = []computer.Display{{ID: "fixture", Primary: true, Bounds: computer.BoundsOf(app.screen.Rect)}}
			grants.granted[f.window.ScopeID] = true
			v.backend = app
			one := &workflowResult{Workflow: workflow.name, call: total.call, capture: total.capture, resize: total.resize,
				compare: total.compare, encode: total.encode, transport: total.transport}
			workflow.run(&workflowRun{t: t, v: v, app: app, timed: timed, result: one})
			total = one
		}
		total.CallMS, total.CaptureMS, total.ResizeMS = workflowP50(total.call), workflowP50(total.capture), workflowP50(total.resize)
		total.CompareMS, total.EncodeMS, total.TransportMS = workflowP50(total.compare), workflowP50(total.encode), workflowP50(total.transport)
		results = append(results, total)
	}
	return results
}

// Without if_changed_from every caller keeps today's images and visual tokens.
func TestSpec012Workflows(t *testing.T) {
	if raceEnabled {
		t.Skip("63 images take minutes under the race detector, and nothing here is concurrent")
	}
	out, rounds := os.Getenv("DOTWAY_SPEC012_WORKFLOWS"), 1
	if out != "" {
		rounds = 5
	}
	results := runWorkflows(t, rounds, out != "")
	want := map[string][3]int{ // calls, images, visual tokens; recorded at 8a70aeb
		"form-entry":    {3, 3, 3450},
		"checkbox-list": {9, 9, 10350},
		"dialog":        {3, 3, 3450},
		"slow-page":     {7, 7, 8050},
		"scrolling":     {7, 7, 8050},
		"idle-screen":   {10, 10, 11960},
	}
	for _, r := range results {
		t.Logf("%-14s calls %2d images %2d tokens %6d text %6d B image %7d B call %7.2f ms", r.Workflow, r.Calls, r.Images, r.VisualTokens, r.TextBytes, r.ImageBytes, r.CallMS)
		if got := [3]int{r.Calls, r.Images, r.VisualTokens}; got != want[r.Workflow] {
			t.Errorf("%q: %v, want %v", r.Workflow, got, want[r.Workflow])
		}
	}
	if out != "" {
		raw, err := json.MarshalIndent(results, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out, append(raw, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
