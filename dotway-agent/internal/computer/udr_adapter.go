package computer

import (
	"context"
	"fmt"
	"image"
	"sync"
	"time"

	"dotway.dev/agent/internal/desktopruntime"
)

type UDRAdapterOptions struct {
	CaptureEnabled bool
	InputEnabled   bool
	CaptureClient  desktopruntime.CaptureClient
	InputBackend   desktopruntime.InputBackend
	InputFence     desktopruntime.InputFence
	CaptureFence   func(context.Context) error
}

type UDRAdapter struct {
	Backend
	runtime *desktopruntime.Runtime

	captureEnabled bool
	inputEnabled   bool
	captureFence   func(context.Context) error

	mu         sync.RWMutex
	lastTarget desktopruntime.Target
	lastFrame  desktopruntime.CaptureResult
	haveFrame  bool
}

func NewUDRAdapter(ctx context.Context, legacy Backend, opts UDRAdapterOptions) (*UDRAdapter, error) {
	if legacy == nil {
		return nil, fmt.Errorf("%w: legacy desktop backend is required for compatibility rollback", ErrUnavailable)
	}
	runtime, err := desktopruntime.Open(ctx, desktopruntime.Config{
		Mode: "auto", MaxConcurrent: 4, MaxInputQueue: 16,
		DefaultTimeout: 2 * time.Second, MaxPixels: MaxCapturePixels,
		InputFence: opts.InputFence, InputBackend: opts.InputBackend,
		CaptureClient: opts.CaptureClient,
	})
	if err != nil {
		return nil, err
	}
	return &UDRAdapter{
		Backend: legacy, runtime: runtime,
		captureEnabled: opts.CaptureEnabled, inputEnabled: opts.InputEnabled,
		captureFence: opts.CaptureFence,
	}, nil
}

func (a *UDRAdapter) CloseUDR() error {
	if a == nil || a.runtime == nil {
		return nil
	}
	a.mu.Lock()
	a.haveFrame = false
	a.lastFrame = desktopruntime.CaptureResult{}
	a.lastTarget = desktopruntime.Target{}
	a.mu.Unlock()
	return a.runtime.Close()
}

func (a *UDRAdapter) SetUDRFeatures(capture, input bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.captureEnabled, a.inputEnabled = capture, input
	if !capture {
		a.haveFrame = false
		a.lastFrame = desktopruntime.CaptureResult{}
		a.lastTarget = desktopruntime.Target{}
	}
	a.mu.Unlock()
}

func (a *UDRAdapter) InvalidateObservation() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.haveFrame = false
	a.lastFrame = desktopruntime.CaptureResult{}
	a.lastTarget = desktopruntime.Target{}
	a.mu.Unlock()
}

func (a *UDRAdapter) RuntimeCapabilities(ctx context.Context) (desktopruntime.Capabilities, error) {
	if a == nil || a.runtime == nil {
		return desktopruntime.Capabilities{}, fmt.Errorf("%w: UDR runtime unavailable", ErrUnavailable)
	}
	return a.runtime.Capabilities(ctx)
}

func (a *UDRAdapter) UDRFeatures() (capture, input bool) {
	if a == nil {
		return false, false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.captureEnabled, a.inputEnabled
}

func imagePoint(p desktopruntime.InputPoint) image.Point { return image.Pt(p.X, p.Y) }

func rectToRuntime(r image.Rectangle) desktopruntime.Rect {
	return desktopruntime.Rect{X: r.Min.X, Y: r.Min.Y, Width: r.Dx(), Height: r.Dy()}
}

func runtimeRect(r desktopruntime.Rect) image.Rectangle {
	return image.Rect(r.X, r.Y, r.X+r.Width, r.Y+r.Height)
}

func (a *UDRAdapter) selectDisplayTarget(ctx context.Context, region *image.Rectangle) (desktopruntime.Target, bool, error) {
	targets, err := a.runtime.Targets(ctx, desktopruntime.TargetQuery{Kinds: []string{"display"}})
	if err != nil {
		return desktopruntime.Target{}, false, err
	}
	if region == nil {
		if len(targets) != 1 {
			// Aggregate/multi-display routing is not a V1 P0 claim. Preserve
			// the prior same-scope implementation until it is qualified.
			return desktopruntime.Target{}, false, nil
		}
		return targets[0], true, nil
	}
	var selected desktopruntime.Target
	found := false
	for _, target := range targets {
		if region.In(runtimeRect(target.Bounds)) {
			if found {
				return desktopruntime.Target{}, false, fmt.Errorf("%w: capture region maps to multiple UDR displays", ErrUnavailable)
			}
			selected, found = target, true
		}
	}
	return selected, found, nil
}

func rgbaFromUDR(frame desktopruntime.CaptureResult) (*image.RGBA, error) {
	if frame.Format != "raw_rgba8" || frame.OutputWidth <= 0 || frame.OutputHeight <= 0 ||
		frame.Stride < frame.OutputWidth*4 || len(frame.Bytes) != frame.Stride*frame.OutputHeight {
		return nil, fmt.Errorf("%w: UDR returned an invalid raw frame", ErrUnavailable)
	}
	return &image.RGBA{
		Pix: frame.Bytes, Stride: frame.Stride,
		Rect: image.Rect(0, 0, frame.OutputWidth, frame.OutputHeight),
	}, nil
}

// rememberObservation keeps the metadata that anchors the next input action.
// The pixels belong to the caller and are not retained here.
func (a *UDRAdapter) rememberObservation(target desktopruntime.Target, frame desktopruntime.CaptureResult) {
	frame.Bytes = nil
	a.mu.Lock()
	a.lastTarget, a.lastFrame, a.haveFrame = target, frame, true
	a.mu.Unlock()
}

func (a *UDRAdapter) captureUDR(ctx context.Context, region *image.Rectangle, native bool) (image.Image, bool, error) {
	if a == nil || a.runtime == nil {
		return nil, false, nil
	}
	a.mu.RLock()
	enabled := a.captureEnabled
	a.mu.RUnlock()
	if !enabled {
		return nil, false, nil
	}
	if a.captureFence != nil {
		if err := a.captureFence(ctx); err != nil {
			return nil, true, err
		}
	}
	target, eligible, err := a.selectDisplayTarget(ctx, region)
	if err != nil || !eligible {
		return nil, eligible, err
	}
	req := desktopruntime.CaptureRequest{
		TargetID: target.ID,
		Output:   desktopruntime.Output{Format: "raw_rgba8"},
	}
	if region != nil {
		r := rectToRuntime(*region)
		req.Region = &r
	}
	if !native {
		source := runtimeRect(target.Bounds)
		if region != nil {
			source = *region
		}
		w, h := CaptureSize(source)
		req.Output.MaxWidth, req.Output.MaxHeight = w, h
	}
	frame, err := a.runtime.Capture(ctx, req)
	if err != nil {
		// A selected UDR cohort that fails must fail closed. Only an
		// ineligible aggregate/multi-display cohort is allowed to use legacy.
		return nil, true, err
	}
	if a.captureFence != nil {
		if err := a.captureFence(ctx); err != nil {
			clear(frame.Bytes)
			return nil, true, err
		}
	}
	img, err := rgbaFromUDR(frame)
	if err != nil {
		clear(frame.Bytes)
		return nil, true, err
	}
	a.rememberObservation(target, frame)
	return img, true, nil
}

func (a *UDRAdapter) Capture(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	if img, eligible, err := a.captureUDR(ctx, region, false); eligible {
		return img, err
	}
	return a.Backend.Capture(ctx, region)
}

func (a *UDRAdapter) CaptureNative(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	if img, eligible, err := a.captureUDR(ctx, region, true); eligible {
		return img, err
	}
	if native, ok := a.Backend.(NativeCapturer); ok {
		return native.CaptureNative(ctx, region)
	}
	return a.Backend.Capture(ctx, region)
}

// Application/window scope stays on the exact legacy scoped implementation
// until the UDR window-target integration can bind the allow callback to one
// worker token. No desktop-wide UDR capture-and-crop fallback is permitted.
func (a *UDRAdapter) WindowAt(ctx context.Context, point image.Point) (Window, error) {
	scoped, ok := a.Backend.(ScopeIdentityDesktop)
	if !ok {
		return Window{}, fmt.Errorf("%w: scoped window identity is unavailable", ErrUnavailable)
	}
	return scoped.WindowAt(ctx, point)
}

func scopedWindowRect(w Window) image.Rectangle {
	return image.Rect(w.X, w.Y, w.X+w.Width, w.Y+w.Height)
}

// sameScopedWindow requires unchanged geometry as well as identity: a window
// that moved during the request no longer matches the frame transform.
func sameScopedWindow(a, b Window) bool {
	return a.ScopeID != "" && a.WindowID != "" &&
		a.ScopeID == b.ScopeID && a.WindowID == b.WindowID && a.Bounds == b.Bounds
}

func (a *UDRAdapter) selectScopedWindowTarget(ctx context.Context, region image.Rectangle, allow func(Window) bool) (desktopruntime.Target, Window, bool, error) {
	if a == nil || a.runtime == nil || allow == nil {
		return desktopruntime.Target{}, Window{}, false, nil
	}
	a.mu.RLock()
	enabled := a.captureEnabled
	a.mu.RUnlock()
	if !enabled {
		return desktopruntime.Target{}, Window{}, false, nil
	}
	current, err := a.Backend.ActiveWindow(ctx)
	if err != nil || !current.Controllable || current.Elevated ||
		current.ScopeID == "" || current.WindowID == "" ||
		!region.In(scopedWindowRect(current)) || !allow(current) {
		// The worker currently exposes exact active-window targets only. Other
		// scoped compositions stay on the legacy ScopedDesktop path, which
		// applies the same allow callback and masks foreign layers.
		return desktopruntime.Target{}, Window{}, false, nil
	}
	targets, err := a.runtime.Targets(ctx, desktopruntime.TargetQuery{Kinds: []string{"window"}})
	if err != nil {
		return desktopruntime.Target{}, Window{}, false, err
	}
	var selected desktopruntime.Target
	found := false
	for _, target := range targets {
		if runtimeRect(target.Bounds) != scopedWindowRect(current) || !region.In(runtimeRect(target.Bounds)) {
			continue
		}
		if found {
			return desktopruntime.Target{}, Window{}, false, fmt.Errorf("%w: scoped UDR window target is ambiguous", ErrWindowChanging)
		}
		selected, found = target, true
	}
	if !found {
		return desktopruntime.Target{}, Window{}, false, nil
	}
	// Re-read identity after worker enumeration. Bounds alone are never
	// authority: the app-scope callback and exact scope/window identity must
	// still match immediately before capture.
	recheck, err := a.Backend.ActiveWindow(ctx)
	if err != nil || !sameScopedWindow(current, recheck) || !allow(recheck) {
		return desktopruntime.Target{}, Window{}, true, fmt.Errorf("%w: scoped window changed before UDR capture", ErrWindowChanging)
	}
	return selected, current, true, nil
}

func (a *UDRAdapter) CaptureScoped(ctx context.Context, region image.Rectangle, allow func(Window) bool) (image.Image, error) {
	scoped, ok := a.Backend.(ScopedDesktop)
	if !ok {
		return nil, fmt.Errorf("%w: scoped capture is unavailable", ErrUnavailable)
	}
	if a.captureFence != nil {
		if err := a.captureFence(ctx); err != nil {
			return nil, err
		}
	}
	target, expected, eligible, err := a.selectScopedWindowTarget(ctx, region, allow)
	if err != nil {
		return nil, err
	}
	if !eligible {
		return scoped.CaptureScoped(ctx, region, allow)
	}
	r := rectToRuntime(region)
	frame, err := a.runtime.Capture(ctx, desktopruntime.CaptureRequest{
		TargetID: target.ID,
		Region:   &r,
		Output:   desktopruntime.Output{Format: "raw_rgba8"},
	})
	if err != nil {
		// Once an exact scoped UDR target is selected, failure is terminal for
		// this request. Never broaden/fallback after selected-backend failure.
		return nil, err
	}
	recheck, recheckErr := a.Backend.ActiveWindow(ctx)
	if recheckErr != nil || !sameScopedWindow(expected, recheck) || !allow(recheck) {
		clear(frame.Bytes)
		return nil, fmt.Errorf("%w: scoped window changed before UDR frame publication", ErrWindowChanging)
	}
	if a.captureFence != nil {
		if err := a.captureFence(ctx); err != nil {
			clear(frame.Bytes)
			return nil, err
		}
	}
	img, err := rgbaFromUDR(frame)
	if err != nil {
		clear(frame.Bytes)
		return nil, err
	}
	a.rememberObservation(target, frame)
	return img, nil
}

var _ Backend = (*UDRAdapter)(nil)
var _ NativeCapturer = (*UDRAdapter)(nil)
var _ ScopedDesktop = (*UDRAdapter)(nil)

// UDRInputFence reuses the existing context-bound Computer Use scope/Stop
// checker. It never grants authority; it only revalidates the caller's current
// verified input context before/between UDR effects.
func UDRInputFence(ctx context.Context, _ desktopruntime.FenceCheck) error {
	return checkInput(ctx, nil)
}

func (a *UDRAdapter) inputSnapshot() (desktopruntime.Target, desktopruntime.CaptureResult, bool) {
	if a == nil || a.runtime == nil {
		return desktopruntime.Target{}, desktopruntime.CaptureResult{}, false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if !a.inputEnabled || !a.haveFrame {
		return desktopruntime.Target{}, desktopruntime.CaptureResult{}, false
	}
	return a.lastTarget, a.lastFrame, true
}

func (a *UDRAdapter) inputGateEnabled() bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.inputEnabled
}

func exactImagePoint(frame desktopruntime.CaptureResult, p image.Point) (desktopruntime.InputPoint, bool) {
	source := frame.Source
	if source.Width <= 0 || source.Height <= 0 || frame.OutputWidth <= 0 || frame.OutputHeight <= 0 ||
		p.X < source.X || p.Y < source.Y || p.X >= source.X+source.Width || p.Y >= source.Y+source.Height {
		return desktopruntime.InputPoint{}, false
	}
	// Invert the legacy/UDR round-to-nearest mapping, then verify the selected
	// pixel round-trips to the exact observed source coordinate. Never click a
	// neighboring pixel merely because resize made the requested point
	// unrepresentable.
	guessX := int(float64(p.X-source.X) * float64(frame.OutputWidth) / float64(source.Width))
	guessY := int(float64(p.Y-source.Y) * float64(frame.OutputHeight) / float64(source.Height))
	for dy := -2; dy <= 2; dy++ {
		for dx := -2; dx <= 2; dx++ {
			x, y := guessX+dx, guessY+dy
			sx, sy, ok := desktopruntime.MapImagePoint(source, frame.OutputWidth, frame.OutputHeight, x, y)
			if ok && sx == p.X && sy == p.Y {
				return desktopruntime.InputPoint{X: x, Y: y}, true
			}
		}
	}
	return desktopruntime.InputPoint{}, false
}

func udrActionContext(target desktopruntime.Target, frame desktopruntime.CaptureResult) desktopruntime.InputActionContext {
	return desktopruntime.InputActionContext{
		TargetID: target.ID, FrameID: frame.FrameID,
		SessionGeneration: target.SessionGeneration, TopologyGeneration: target.TopologyGeneration,
	}
}

func (a *UDRAdapter) finishUDRInput(receipt desktopruntime.InputReceipt, err error) error {
	if receipt.Phase == "sequence_completed" || receipt.Phase == "outcome_unknown" {
		a.mu.Lock()
		a.haveFrame = false
		a.lastFrame = desktopruntime.CaptureResult{}
		a.lastTarget = desktopruntime.Target{}
		a.mu.Unlock()
	}
	if err == nil {
		return nil
	}
	if receipt.Phase == "blocked_before_send" {
		return fmt.Errorf("%w: %v", ErrInputNotSent, err)
	}
	return err
}

func (a *UDRAdapter) Move(ctx context.Context, point image.Point) error {
	if !a.inputGateEnabled() {
		if pointer, legacyOK := a.Backend.(PointerController); legacyOK {
			return pointer.Move(ctx, point)
		}
		return fmt.Errorf("%w: pointer input is unavailable", ErrUnavailable)
	}
	target, frame, ok := a.inputSnapshot()
	if !ok {
		return fmt.Errorf("%w: UDR pointer input requires a fresh observed frame", ErrInputNotSent)
	}
	local, ok := exactImagePoint(frame, point)
	if !ok {
		return fmt.Errorf("%w: pointer coordinate is not exactly representable by the observed frame", ErrInputNotSent)
	}
	receipt, err := a.runtime.Move(ctx, desktopruntime.MoveInputRequest{
		Context: udrActionContext(target, frame), Point: local,
	})
	return a.finishUDRInput(receipt, err)
}

func (a *UDRAdapter) Click(ctx context.Context, point image.Point, button string, double bool) error {
	count := 1
	if double {
		count = 2
	}
	return a.ClickWithOptions(ctx, point, button, count, 0)
}

func (a *UDRAdapter) ClickWithOptions(ctx context.Context, point image.Point, button string, count int, modifiers Modifier) error {
	if !a.inputGateEnabled() {
		if clicker, legacyOK := a.Backend.(ClickController); legacyOK {
			return clicker.ClickWithOptions(ctx, point, button, count, modifiers)
		}
		return a.Backend.Click(ctx, point, button, count == 2)
	}
	if modifiers != 0 {
		return fmt.Errorf("%w: UDR click modifiers are not supported by the V1B contract", ErrInputNotSent)
	}
	target, frame, ok := a.inputSnapshot()
	if !ok {
		return fmt.Errorf("%w: UDR click requires a fresh observed frame", ErrInputNotSent)
	}
	local, ok := exactImagePoint(frame, point)
	if !ok {
		return fmt.Errorf("%w: pointer coordinate is not exactly representable by the observed frame", ErrInputNotSent)
	}
	receipt, err := a.runtime.Click(ctx, desktopruntime.ClickInputRequest{
		Context: udrActionContext(target, frame), Point: local, Button: button, Count: count,
	})
	return a.finishUDRInput(receipt, err)
}

func (a *UDRAdapter) Scroll(ctx context.Context, point image.Point, dx, dy int) error {
	if !a.inputGateEnabled() {
		if pointer, legacyOK := a.Backend.(PointerController); legacyOK {
			return pointer.Scroll(ctx, point, dx, dy)
		}
		return fmt.Errorf("%w: scroll input is unavailable", ErrUnavailable)
	}
	target, frame, ok := a.inputSnapshot()
	if !ok {
		return fmt.Errorf("%w: UDR scroll requires a fresh observed frame", ErrInputNotSent)
	}
	local, ok := exactImagePoint(frame, point)
	if !ok {
		return fmt.Errorf("%w: scroll coordinate is not exactly representable by the observed frame", ErrInputNotSent)
	}
	receipt, err := a.runtime.Scroll(ctx, desktopruntime.ScrollInputRequest{
		Context: udrActionContext(target, frame), Point: local, DX: dx, DY: dy,
	})
	return a.finishUDRInput(receipt, err)
}

func modifierNamesForUDR(mods Modifier) []string {
	var out []string
	if mods&ModCtrl != 0 {
		out = append(out, "ctrl")
	}
	if mods&ModAlt != 0 {
		out = append(out, "alt")
	}
	if mods&ModShift != 0 {
		out = append(out, "shift")
	}
	if mods&ModMeta != 0 {
		out = append(out, "meta")
	}
	return out
}

func (a *UDRAdapter) Key(ctx context.Context, chord KeyChord) error {
	if !a.inputGateEnabled() {
		if keyer, legacyOK := a.Backend.(Keyer); legacyOK {
			return keyer.Key(ctx, chord)
		}
		return fmt.Errorf("%w: keyboard input is unavailable", ErrUnavailable)
	}
	target, frame, ok := a.inputSnapshot()
	if !ok {
		return fmt.Errorf("%w: UDR keyboard input requires a fresh observed target", ErrInputNotSent)
	}
	receipt, err := a.runtime.Key(ctx, desktopruntime.KeyInputRequest{
		Context: udrActionContext(target, frame),
		Chord:   desktopruntime.KeyChord{Key: chord.Key, Modifiers: modifierNamesForUDR(chord.Mods)},
		Repeat:  1,
	})
	return a.finishUDRInput(receipt, err)
}

func (a *UDRAdapter) Type(ctx context.Context, text string, delay time.Duration) error {
	if !a.inputGateEnabled() {
		return a.Backend.Type(ctx, text, delay)
	}
	target, frame, ok := a.inputSnapshot()
	if !ok {
		return fmt.Errorf("%w: UDR text input requires a fresh observed target", ErrInputNotSent)
	}
	receipt, err := a.runtime.TypeText(ctx, desktopruntime.TypeTextInputRequest{
		Context: udrActionContext(target, frame), Text: text, Delay: delay,
	})
	return a.finishUDRInput(receipt, err)
}

func (a *UDRAdapter) Draw(ctx context.Context, points []image.Point) error {
	if !a.inputGateEnabled() {
		if drawer, legacyOK := a.Backend.(Drawer); legacyOK {
			return drawer.Draw(ctx, points)
		}
		return fmt.Errorf("%w: drag input is unavailable", ErrUnavailable)
	}
	target, frame, ok := a.inputSnapshot()
	if !ok {
		return fmt.Errorf("%w: UDR drag requires a fresh observed frame", ErrInputNotSent)
	}
	if len(points) < 2 || len(points) > 65 {
		return fmt.Errorf("%w: drag requires 2-65 observed points", ErrInputNotSent)
	}
	from, ok := exactImagePoint(frame, points[0])
	if !ok {
		return fmt.Errorf("%w: drag start is not exactly representable by the observed frame", ErrInputNotSent)
	}
	to, ok := exactImagePoint(frame, points[len(points)-1])
	if !ok {
		return fmt.Errorf("%w: drag end is not exactly representable by the observed frame", ErrInputNotSent)
	}
	receipt, err := a.runtime.Drag(ctx, desktopruntime.DragInputRequest{
		Context: udrActionContext(target, frame), From: from, To: to, Button: "left",
		Steps: len(points) - 1, Duration: requestedDragHold(ctx, 50*time.Millisecond),
	})
	return a.finishUDRInput(receipt, err)
}

var _ PointerController = (*UDRAdapter)(nil)
var _ ClickController = (*UDRAdapter)(nil)
var _ Keyer = (*UDRAdapter)(nil)
var _ Drawer = (*UDRAdapter)(nil)
