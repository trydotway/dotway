package tools

import (
	"context"
	"errors"
	"image"
	"image/color"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

// v2Fixture records every OS effect in order and supports keys, activation
// and native capture.
type v2Fixture struct {
	*guardedDesktopFixture
	events      []string
	keys        int
	onKey       func()
	activateWin computer.Window
	activateErr error
	opened      []string
	frames      func(n int) image.Image
	frameCount  int
}

func newV2Fixture() *v2Fixture {
	g := newGuardedDesktopFixture()
	g.window = computer.Window{Title: "Book6 - Excel", Bounds: computer.Bounds{Width: 600, Height: 400},
		WindowID: "11111111111111111111111111111111", ScopeID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ProcessName: "EXCEL.EXE"}
	return &v2Fixture{guardedDesktopFixture: g}
}

func (f *v2Fixture) Click(ctx context.Context, p image.Point, button string, double bool) error {
	f.events = append(f.events, "click")
	return f.guardedDesktopFixture.Click(ctx, p, button, double)
}
func (f *v2Fixture) Type(ctx context.Context, text string, d time.Duration) error {
	f.events = append(f.events, "type:"+text)
	return f.guardedDesktopFixture.Type(ctx, text, d)
}
func (f *v2Fixture) Key(_ context.Context, chord computer.KeyChord) error {
	f.keys++
	f.events = append(f.events, "key:"+chord.String())
	if f.onKey != nil {
		f.onKey()
	}
	return nil
}
func (f *v2Fixture) Activate(context.Context, computer.AppTarget) (computer.Window, error) {
	f.events = append(f.events, "activate")
	if f.activateErr != nil {
		return computer.Window{}, f.activateErr
	}
	f.window = f.activateWin
	return f.activateWin, nil
}
func (f *v2Fixture) OpenApp(_ context.Context, app string) error {
	f.opened = append(f.opened, app)
	return computer.ErrAppNotFound
}
func (f *v2Fixture) Capture(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	if f.frames != nil {
		f.frameCount++
		f.captures++
		return f.frames(f.frameCount), nil
	}
	return f.guardedDesktopFixture.Capture(ctx, region)
}
func (f *v2Fixture) CaptureNative(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	return f.Capture(ctx, region)
}

var noSettle = map[string]any{"timeout_ms": 0}
var fastSettle = map[string]any{"min_ms": 0, "stable_ms": 15, "timeout_ms": 400}

func v2Args(actions ...any) map[string]any {
	return map[string]any{"contract": 2, "actions": actions, "settle": noSettle, "observe": map[string]any{"mode": "none"}}
}

func runV2(t *testing.T, v *visionRuntime, args map[string]any) (map[string]any, map[string]any, []map[string]any) {
	t.Helper()
	result, err := v.desktopUse(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	response := result.(map[string]any)
	state := response["structuredContent"].(map[string]any)
	return response, state, state["receipts"].([]map[string]any)
}

func TestDesktopUseV2TypeTranslatesTabAndEnter(t *testing.T) {
	f := newV2Fixture()
	v := &visionRuntime{backend: f}
	response, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "type", "text": "W1\t12\t42\n"}))
	want := "type:W1,key:tab,type:12,key:tab,type:42,key:enter"
	if got := strings.Join(f.events, ","); got != want || response["isError"] == true || state["status"] != "ready" {
		t.Fatalf("events=%s state=%#v", got, state)
	}
	if receipts[0]["phase"] != phaseDispatched || receipts[0]["input_dispatched"] != true || receipts[0]["segments"] != 6 {
		t.Fatalf("receipt=%#v", receipts[0])
	}
}

func TestDesktopUseV2StopsBeforeNextActionWhenComputerUseRevisionChanges(t *testing.T) {
	f := newV2Fixture()
	var revision atomic.Int64
	revision.Store(1)
	f.onKey = func() {
		revision.Store(2)
	}
	v := &visionRuntime{
		backend:       f,
		blocked:       func() bool { return false },
		stateRevision: revision.Load,
	}
	response, state, receipts := runV2(t, v, v2Args(
		map[string]any{"type": "key", "keys": "enter"},
		map[string]any{"type": "key", "keys": "tab"},
	))
	if response["isError"] == true || state["status"] != "stopped" || state["code"] != "COMPUTER_USE_STATE_CHANGED" {
		t.Fatalf("state revision change did not stop batch: %#v", state)
	}
	if f.keys != 1 || receipts[0]["phase"] != phaseDispatched || receipts[1]["phase"] != phaseBlocked ||
		receipts[1]["input_dispatched"] == true {
		t.Fatalf("action after state change reached input: keys=%d receipts=%#v", f.keys, receipts)
	}
}

func TestDesktopUseV2LiteralNewlineAndCommit(t *testing.T) {
	f := newV2Fixture()
	v := &visionRuntime{backend: f}
	runV2(t, v, v2Args(map[string]any{"type": "type", "text": "=SUM(Table1[Members])", "commit": "enter"}))
	if got := strings.Join(f.events, ","); got != "type:=SUM(Table1[Members]),key:enter" {
		t.Fatalf("events=%s", got)
	}
	f.events = nil
	runV2(t, v, v2Args(map[string]any{"type": "type", "text": "a\tb", "tab": "literal"}))
	if got := strings.Join(f.events, ","); got != "type:a\tb" {
		t.Fatalf("literal tab events=%q", got)
	}
}

// Book4 replay: the click inserts a chart and closes the menu; focus moves to
// a window outside the scope. This is not an error.
func TestDesktopUseV2FocusMoveAfterDispatchIsNotError(t *testing.T) {
	for _, settle := range []map[string]any{noSettle, fastSettle} {
		f := newV2Fixture()
		f.onClick = func() {
			f.window = computer.Window{Title: "Secret chat - Browser", Bounds: computer.Bounds{Width: 300, Height: 200},
				WindowID: "22222222222222222222222222222222", ScopeID: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", ProcessName: "browser.exe"}
		}
		v := &visionRuntime{backend: f}
		args := v2Args(map[string]any{"type": "click", "x": 10, "y": 10}, map[string]any{"type": "key", "keys": "enter"})
		args["settle"] = settle
		args["observe"] = map[string]any{"mode": "window"}
		response, state, receipts := runV2(t, v, args)
		if response["isError"] == true || state["status"] != "stopped" || receipts[0]["phase"] != phaseFocusMoved ||
			receipts[0]["input_dispatched"] != true || receipts[1]["phase"] != phaseSkipped || f.keys != 0 {
			t.Fatalf("settle=%v state=%#v", settle, state)
		}
		if state["retryable"] != false || state["input_dispatched"] != true {
			t.Fatalf("dispatched batch must not be retryable: %#v", state)
		}
		for _, block := range response["content"].([]any) {
			if block.(map[string]any)["type"] == "image" {
				t.Fatal("frame of an out-of-scope window leaked")
			}
		}
		scope := state["window_scope"].(map[string]any)
		if scope["in_scope"] != false || scope["title"] != nil || state["window"].(computer.Window).Title != "" {
			t.Fatalf("out-of-scope title leaked: %#v", state)
		}
	}
}

func TestDesktopUseV2BlockedBeforeSendIsRetryable(t *testing.T) {
	f := newV2Fixture()
	v := &visionRuntime{backend: f}
	args := v2Args(map[string]any{"type": "click", "x": 10, "y": 10})
	args["expected_scope"] = "cccccccccccccccccccccccccccccccc"
	response, state, receipts := runV2(t, v, args)
	if response["isError"] != true || state["status"] != "blocked" || state["retryable"] != true ||
		receipts[0]["phase"] != phaseBlocked || len(f.events) != 0 || v.epoch != 0 {
		t.Fatalf("blocked batch reached input or is not retryable: %#v events=%v", state, f.events)
	}
}

func TestDesktopUseV2SameScopeDialogAllowed(t *testing.T) {
	f := newV2Fixture()
	f.onClick = func() {
		if f.clicks == 1 { // Create Table dialog of the same process
			f.window = computer.Window{Title: "Create Table", Bounds: computer.Bounds{X: 495, Y: 481, Width: 360, Height: 193},
				WindowID: "33333333333333333333333333333333", ScopeID: f.window.ScopeID, ProcessName: "EXCEL.EXE"}
		}
	}
	v := &visionRuntime{backend: f}
	response, state, receipts := runV2(t, v, v2Args(
		map[string]any{"type": "click", "x": 214, "y": 130},
		map[string]any{"type": "click", "x": 653, "y": 640},
	))
	if response["isError"] == true || state["status"] != "ready" || f.clicks != 2 || receipts[1]["phase"] != phaseDispatched {
		t.Fatalf("same-scope dialog blocked: %#v", state)
	}
}

func TestDesktopUseV2KeyRepeatStopsOnFocusDrift(t *testing.T) {
	f := newV2Fixture()
	f.onKey = func() { f.window.ScopeID = "dddddddddddddddddddddddddddddddd" }
	v := &visionRuntime{backend: f}
	response, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "key", "keys": "ctrl+t", "repeat": 3}))
	if response["isError"] == true || state["status"] != "stopped" || f.keys != 1 || receipts[0]["phase"] != phaseFocusMoved {
		t.Fatalf("focus drift during repeat: keys=%d state=%#v", f.keys, state)
	}
	if f.events[0] != "key:ctrl+t" {
		t.Fatalf("chord=%v", f.events)
	}
}

func solid(c uint8) image.Image {
	im := image.NewRGBA(image.Rect(0, 0, 64, 36))
	for i := range im.Pix {
		im.Pix[i] = c
	}
	return im
}

func TestDesktopUseV2SettleReportsChangeAndStability(t *testing.T) {
	f := newV2Fixture()
	f.frames = func(n int) image.Image {
		switch {
		case n == 1:
			return solid(10) // baseline before the click
		case n < 4:
			return solid(uint8(60 + 40*n)) // animating
		default:
			return solid(250)
		}
	}
	v := &visionRuntime{backend: f}
	args := v2Args(map[string]any{"type": "click", "x": 10, "y": 10})
	args["settle"] = fastSettle
	_, state, receipts := runV2(t, v, args)
	settle, ok := receipts[0]["settle"].(map[string]any)
	if !ok || receipts[0]["phase"] != phaseSettled || settle["settled"] != true || settle["changed"] != true || state["status"] != "ready" {
		t.Fatalf("settle receipt=%#v", receipts[0])
	}
	// No visual change: settled but unchanged.
	f.frames = func(int) image.Image { return solid(250) }
	_, _, receipts = runV2(t, v, args)
	if s := receipts[0]["settle"].(map[string]any); s["settled"] != true || s["changed"] != false {
		t.Fatalf("unchanged settle=%#v", s)
	}
}

func TestDesktopUseV2ImageSpaceClickAndStaleFrame(t *testing.T) {
	f := newV2Fixture()
	v := &visionRuntime{backend: f}
	stale := v2Args(map[string]any{"type": "click", "x": 10, "y": 10, "space": "image"})
	if response, state, _ := runV2(t, v, stale); response["isError"] != true || state["code"] != "STALE_FRAME" || f.clicks != 0 {
		t.Fatalf("image click without frame: %#v", state)
	}
	args := v2Args(map[string]any{"type": "observe", "mode": "window", "max_edge": 300},
		map[string]any{"type": "click", "x": 10, "y": 20, "space": "image"})
	response, state, receipts := runV2(t, v, args)
	pt, _ := receipts[1]["screen_point"].([]int)
	if response["isError"] == true || f.clicks != 1 || len(pt) != 2 || pt[0] != 20 || pt[1] != 40 {
		t.Fatalf("image-space click: %#v", state)
	}
}

func TestDesktopUseV2ObserveReturnsJPEGWithGeometry(t *testing.T) {
	f := newV2Fixture()
	v := &visionRuntime{backend: f}
	args := map[string]any{"contract": 2, "actions": []any{map[string]any{"type": "verify", "condition": map[string]any{"window_in_scope": true}}},
		"observe": map[string]any{"mode": "window", "max_edge": 300}}
	response, state, receipts := runV2(t, v, args)
	content := response["content"].([]any)
	img := content[0].(map[string]any)
	cs, _ := state["coordinate_space"].(map[string]any)
	if img["mimeType"] != "image/jpeg" || state["image_width"] != 300 || state["image_height"] != 200 || cs == nil || cs["scale_x"] != 2.0 ||
		receipts[0]["phase"] != phaseVerified {
		t.Fatalf("observation=%#v", state)
	}
	if _, _, r := runV2(t, v, v2Args(map[string]any{"type": "verify", "condition": map[string]any{"title_contains": "excel"}})); r[0]["phase"] != phaseVerified {
		t.Fatalf("title verify=%#v", r[0])
	}
}

// OD-014-02: desktop_use answers in JPEG 80 at 1280 px unless the caller asks
// for something else. The screen_capture tools keep WebP 75.
func TestDesktopUseV2PictureDefaults(t *testing.T) {
	for _, observe := range []map[string]any{{}, {"mode": "full"}, {"mode": "delta"}} {
		spec, err := parseObserve(observe)
		if err != nil || spec.Format != "jpeg" || spec.MaxEdge != 1280 {
			t.Fatalf("%v: %+v, %v", observe, spec, err)
		}
	}
	if spec, err := parseObserve(map[string]any{"mode": "thumb"}); err != nil || spec.Format != "jpeg" || spec.MaxEdge != 320 {
		t.Fatalf("thumb: %+v, %v", spec, err)
	}
	if opts, err := parseScreenCaptureOptions(nil); err != nil || opts.format != "webp" || opts.quality != 75 || opts.maxEdge != 1280 {
		t.Fatalf("screen_capture: %+v, %v", opts, err)
	}
	v := &visionRuntime{backend: newV2Fixture()}
	check := map[string]any{"type": "verify", "condition": map[string]any{"window_in_scope": true}}
	for format, want := range map[string]string{"": "image/jpeg", "jpeg": "image/jpeg", "webp": "image/webp", "png": "image/png"} {
		args := map[string]any{"contract": 2, "actions": []any{check}}
		look := map[string]any{"contract": 2, "actions": []any{map[string]any{"type": "observe"}}, "observe": map[string]any{"mode": "none"}}
		if format != "" {
			args["observe"] = map[string]any{"format": format}
			look["actions"].([]any)[0].(map[string]any)["format"] = format
		}
		for name, call := range map[string]map[string]any{"final picture": args, "observe step": look} {
			response, state, _ := runV2(t, v, call)
			content, _ := response["content"].([]any)
			if len(content) == 0 || content[0].(map[string]any)["mimeType"] != want {
				t.Errorf("%s with format %q is not %s: %v", name, format, want, state)
			}
		}
	}
}

// stable_ms 0 waits min_ms and looks at no pixels, but still stops when another
// application takes the front.
func TestDesktopUseV2FixedWait(t *testing.T) {
	f := newV2Fixture()
	v := &visionRuntime{backend: f}
	pace := map[string]any{"min_ms": 40, "stable_ms": 0, "timeout_ms": 40}
	move := func(keys string) map[string]any { return map[string]any{"type": "key", "keys": keys, "settle": pace} }
	started := time.Now()
	_, state, receipts := runV2(t, v, v2Args(move("left"), move("up"), move("left")))
	took := time.Since(started)
	if state["status"] != "ready" || f.keys != 3 || f.captures != 0 || took < 120*time.Millisecond {
		t.Fatalf("keys %d, captures %d, %v: %v", f.keys, f.captures, took, state)
	}
	for _, rec := range receipts {
		if rec["phase"] != phaseDispatched || rec["waited_ms"] != int64(40) || rec["settle"] != nil {
			t.Fatalf("receipt %v", rec)
		}
	}
	f.keys, f.onKey = 0, func() { f.window.ScopeID = "dddddddddddddddddddddddddddddddd" }
	if _, state, _ := runV2(t, v, v2Args(move("left"), move("up"))); state["status"] != "stopped" || f.keys != 1 {
		t.Fatalf("after a focus change: keys %d, %v", f.keys, state)
	}
}

func TestDesktopUseV2VerifyFailureIsError(t *testing.T) {
	f := newV2Fixture()
	v := &visionRuntime{backend: f}
	response, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "verify", "condition": map[string]any{"title_contains": "Save As"}}))
	if response["isError"] != true || state["status"] != "verify_failed" || receipts[0]["phase"] != phaseVerifyFail {
		t.Fatalf("verify failure: %#v", state)
	}
}

func TestDesktopUseV2ActivateAndOpen(t *testing.T) {
	f := newV2Fixture()
	f.window = computer.Window{Title: "Claude", Bounds: computer.Bounds{Width: 800, Height: 600}, WindowID: "44444444444444444444444444444444", ScopeID: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"}
	f.activateWin = computer.Window{Title: "Book6 - Excel", Bounds: computer.Bounds{Width: 600, Height: 400}, WindowID: "11111111111111111111111111111111", ScopeID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	v := &visionRuntime{backend: f}
	response, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "activate", "app": "Excel"}, map[string]any{"type": "key", "keys": "ctrl+n"}))
	if response["isError"] == true || state["status"] != "ready" || f.keys != 1 || receipts[0]["input_dispatched"] != false {
		t.Fatalf("activate then key: %#v", state)
	}
	f.activateErr = computer.ErrActivationDenied
	response, state, _ = runV2(t, v, v2Args(map[string]any{"type": "open", "app": "Excel"}))
	if response["isError"] != true || state["code"] != "ACTIVATION_DENIED" || len(f.opened) != 0 || state["retryable"] != true {
		t.Fatalf("denied activation must not launch a second instance: %#v opened=%v", state, f.opened)
	}
}

func TestDesktopUseV2RejectsInvalidBatchBeforeInput(t *testing.T) {
	f := newV2Fixture()
	v := &visionRuntime{backend: f}
	for _, a := range []map[string]any{
		{"type": "key", "keys": "ctrl+"},
		{"type": "type", "text": "x", "newline": "crlf"},
		{"type": "open", "app": `C:\Windows\system32\cmd.exe`},
		{"type": "click", "x": 1, "y": 1, "extra": true},
		{"type": "wait_for", "condition": map[string]any{"title_contains": "a", "window_change": true}},
		{"type": "observe", "mode": "region"},
	} {
		if _, err := v.desktopUse(t.Context(), v2Args(map[string]any{"type": "click", "x": 1, "y": 1}, a)); err == nil {
			t.Fatalf("invalid action accepted: %#v", a)
		}
	}
	if len(f.events) != 0 || v.epoch != 0 {
		t.Fatalf("invalid batch reached input: %v", f.events)
	}
	if _, err := v.desktopUse(t.Context(), map[string]any{"contract": 3, "actions": []any{clickAction()}}); err == nil {
		t.Fatal("unknown contract accepted")
	}
}

func TestDesktopUseV2NoKeyerRejectsKeyBatch(t *testing.T) {
	f := newGuardedDesktopFixture()
	v := &visionRuntime{backend: f}
	_, err := v.desktopUse(t.Context(), v2Args(map[string]any{"type": "key", "keys": "enter"}))
	if !errors.Is(err, computer.ErrUnavailable) || f.clicks != 0 {
		t.Fatalf("key without Keyer: %v", err)
	}
}

func TestDesktopImageHelpers(t *testing.T) {
	if w, h := targetSize(2560, 1440, 1456); w != 1456 || h != 819 {
		t.Fatalf("targetSize=%dx%d", w, h)
	}
	if w, h := targetSize(300, 200, 1456); w != 300 || h != 200 {
		t.Fatal("must not upscale")
	}
	src := image.NewRGBA(image.Rect(0, 0, 4, 2))
	for x := 0; x < 4; x++ {
		for y := 0; y < 2; y++ {
			v := uint8(0)
			if x%2 == 1 {
				v = 200
			}
			src.Set(x, y, color.RGBA{v, v, v, 255})
		}
	}
	out := resizeArea(src, 2, 1)
	if r := out.RGBAAt(0, 0).R; r != 100 || out.Bounds().Dx() != 2 {
		t.Fatalf("area average=%d", r)
	}
	if sampleThumb(solid(10)) == sampleThumb(solid(200)) || sampleThumb(solid(10)) != sampleThumb(solid(10)) {
		t.Fatal("thumb hash must be deterministic and sensitive")
	}
	cs := newCoordinateSpace(image.Rect(-9, -9, 2569, 1411), 1456, 802, 3)
	if p, ok := cs.toScreen(image.Pt(728, 401)); !ok || p.X != 1280 || p.Y != 701 {
		t.Fatalf("toScreen=%v", p)
	}
	if _, ok := cs.toScreen(image.Pt(1456, 0)); ok {
		t.Fatal("out-of-frame point accepted")
	}
	if segs := splitTypeSegments("a\r\nb", "enter", "key", "none"); len(segs) != 3 || segs[1].key != "enter" {
		t.Fatalf("CRLF segments=%#v", segs)
	}
}
