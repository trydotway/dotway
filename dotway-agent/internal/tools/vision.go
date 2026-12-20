package tools

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/policy"
)

type desktopFrame struct {
	data          string
	hash          string
	capturedAt    time.Time
	epoch         uint64
	width, height int
	bytes         int
	mime          string
	mode          string
	space         *coordinateSpace
	health        *pixelHealth
}

type desktopActor struct {
	device string
	actor  string
}

type desktopWatch struct {
	interval time.Duration
	lastPoll time.Time
}

type visionRuntime struct {
	standby       standbyPool
	blocked       func() bool
	backend       computer.Backend
	indicator     computer.ControlIndicator
	scopes        desktopGrants
	legacyDesktop bool
	calls         chan struct{}
	localStop     func()
	epoch         uint64 // Local input generation; it does not track external user or application changes.

	frameOwner desktopActor
	frame      *desktopFrame
	watches    map[desktopActor]desktopWatch
	space      *spaceRecord // geometry of the latest contract-v2 observation
	semantic   *semanticBatch
}

// deviceGrant authorizes every controllable application once the device
// owner has turned on Computer Use in the Dotway Portal. The Gateway asserts
// that grant on each request frame; guard refuses desktop work without it.
// Uncontrollable windows (Dotway itself, the desktop shell, elevated, secure
// or unidentified windows) stay masked and refused by checkScope.
type deviceGrant struct{}

func (deviceGrant) Allows(scopeID string) bool { return scopeID != "" }
func (deviceGrant) Generation() uint64         { return 0 }

func registerVision(r *engine.Registry, ctx context.Context, _ string) {
	legacy := os.Getenv("DOTWAY_LEGACY_DESKTOP_USE") == "1"
	if ctx != nil {
		mode := "device_grant"
		if computerUseBlocked() {
			mode = "blocked_locally"
		} else if legacy {
			mode = "legacy_opt_in"
		}
		if manager, err := policy.Global(); err == nil {
			manager.Audit(policy.DesktopModeEvent, "success", map[string]any{"scope_mode": mode})
		}
	}
	_ = registerVisionRuntime(r, &visionRuntime{
		backend: computer.New(), scopes: deviceGrant{}, legacyDesktop: legacy, blocked: computerUseBlocked,
	})
}

// computerUseBlocked is the local kill switch. Permission to use the desktop
// comes only from the owner's device-level switch in the Dotway Portal; this
// device can still refuse it.
func computerUseBlocked() bool {
	manager, err := policy.Global()
	return err == nil && manager.Config().ComputerUseBlocked
}

// computerUseShowShell is the local FR-045 policy: false (default) masks the
// taskbar/dock, wallpaper and desktop icons in scoped captures.
func computerUseShowShell() bool {
	manager, err := policy.Global()
	return err == nil && manager.Config().ComputerUseShowShell
}

func computerUseGranted(ctx context.Context) bool {
	return engine.ExecutionMetaFromContext(ctx).ComputerUse
}

func registerVisionBackend(r *engine.Registry, backend computer.Backend) error {
	return registerVisionRuntime(r, &visionRuntime{backend: backend})
}

func registerVisionRuntime(r *engine.Registry, vision *visionRuntime) error {
	vision.calls = make(chan struct{}, 1)
	vision.watches = make(map[desktopActor]desktopWatch)
	if vision.indicator == nil {
		vision.indicator, _ = vision.backend.(computer.ControlIndicator)
	}
	if vision.localStop == nil {
		vision.localStop = persistComputerUseLocalStop
	}
	handlers := map[string]engine.Handler{
		"screen.capture":           vision.screenCapture,
		"screen.capture_region":    vision.screenCaptureRegion,
		"screen.get_latest":        vision.screenGetLatest,
		"screen.watch_changes":     vision.screenWatchChanges,
		"screen.get_active_window": vision.screenGetActiveWindow,
		"screen.get_displays":      vision.screenGetDisplays,
		"desktop.click":            vision.desktopClick,
		"desktop.use":              vision.desktopUse,
		"desktop.capabilities":     vision.desktopCapabilities,
		"desktop.find_elements":    vision.desktopFindElements,
		"desktop.read_value":       vision.desktopReadValue,
		"desktop.type":             vision.desktopType,
		"desktop.read_clipboard":   vision.readDesktopClipboard,
		"desktop.write_clipboard":  vision.writeDesktopClipboard,
	}
	for name, handler := range handlers {
		// Capabilities only reports state, so it explains a missing grant
		// instead of failing; every other desktop tool needs the grant.
		if err := r.Register(name, vision.guard(handler, name, name != "desktop.capabilities")); err != nil {
			return err
		}
	}
	return nil
}

func persistComputerUseLocalStop() {
	manager, err := policy.Global()
	if err != nil {
		return
	}
	_ = manager.Set("computerUseBlocked", true)
	manager.Audit(policy.DesktopModeEvent, "refused", map[string]any{"reason": "local_stop"})
}

func desktopControlMode(name string, args map[string]any) (computer.ControlMode, bool) {
	switch name {
	case "screen.capture", "screen.capture_region", "screen.get_latest",
		"desktop.find_elements", "desktop.read_value", "desktop.read_clipboard":
		return computer.ControlObserving, true
	case "desktop.click", "desktop.type", "desktop.write_clipboard":
		return computer.ControlControlling, true
	case "desktop.use":
		raw, ok := args["actions"].([]any)
		if !ok || len(raw) == 0 {
			return "", false
		}
		mode := computer.ControlObserving
		for _, item := range raw {
			action, ok := item.(map[string]any)
			if !ok {
				return "", false
			}
			kind, _ := action["type"].(string)
			if v2Mutating[kind] || kind == "draw" {
				mode = computer.ControlControlling
			}
		}
		return mode, true
	default:
		return "", false
	}
}

func localStopResult(result any) (any, bool) {
	m, ok := result.(map[string]any)
	if !ok || m == nil {
		return result, false
	}
	m["isError"] = true
	state, _ := m["structuredContent"].(map[string]any)
	if state == nil {
		state = map[string]any{}
		m["structuredContent"] = state
	}
	state["status"] = "stopped"
	state["code"] = "LOCAL_STOP"
	state["retryable"] = false
	content, _ := m["content"].([]any)
	content = append(content, map[string]any{"type": "text", "text": computer.ErrLocalStop.Error()})
	m["content"] = content
	return m, true
}

func (v *visionRuntime) withControlIndicator(ctx context.Context, name string, args map[string]any, handler engine.Handler) (any, error) {
	mode, active := desktopControlMode(name, args)
	if !active || v.indicator == nil {
		return handler(ctx, args)
	}
	// Do not flash or create an inaccessible overlay for a locked, detached or
	// otherwise unavailable desktop. The native preflight is read-only.
	if err := v.backend.CheckCaptureSession(ctx); err != nil {
		v.revokePresentation()
		return nil, err
	}
	key := v.presentationKey(ctx)
	lease, err := v.beginPresentation(ctx, key, mode)
	if err != nil {
		return nil, fmt.Errorf("%w: Dotway Agent indicator could not be shown", errors.Join(computer.ErrUnavailable, err))
	}
	controlled, cancel := context.WithCancelCause(ctx)
	defer cancel(context.Canceled)
	released := false
	defer func() {
		if !released {
			_ = lease.Close()
		}
	}()
	stop := func() {
		cancel(computer.ErrLocalStop)
		if v.localStop != nil {
			v.localStop()
		}
	}
	finished := make(chan struct{})
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		select {
		case <-lease.Stopped():
			stop()
		case <-finished:
		case <-controlled.Done():
		}
	}()
	var result any
	var callErr error
	if !signalled(lease.Stopped()) && controlled.Err() == nil {
		result, callErr = handler(controlled, args)
	} else {
		callErr = controlled.Err()
	}
	close(finished)
	<-joined
	cause := context.Cause(controlled)
	cancel(context.Canceled)
	payload, _ := result.(map[string]any)
	var closeErr error
	if callErr == nil && cause == nil && payload["isError"] != true && !signalled(lease.Stopped()) && v.parkPresentation(ctx, key, lease, mode) {
		released = true
	} else {
		closeErr = lease.Close()
		released = true
		if signalled(lease.Stopped()) && !errors.Is(cause, computer.ErrLocalStop) {
			stop()
			cause = computer.ErrLocalStop
		}
	}
	if errors.Is(cause, computer.ErrLocalStop) {
		if projected, ok := localStopResult(result); ok {
			return projected, errors.Join(callErr, closeErr)
		}
		return nil, errors.Join(computer.ErrLocalStop, callErr, closeErr)
	}
	return result, errors.Join(callErr, closeErr)
}

func (v *visionRuntime) guard(handler engine.Handler, name string, needsGrant bool) engine.Handler {
	return func(ctx context.Context, args map[string]any) (any, error) {
		if v.backend == nil {
			return nil, fmt.Errorf("%w: no native computer-use adapter for this platform", computer.ErrUnavailable)
		}
		blocked := computerUseBlocked()
		if !computerUseGranted(ctx) || blocked {
			v.revokePresentation()
		}
		if needsGrant && blocked {
			return nil, fmt.Errorf("%w: Computer Use is turned off locally on this device (`dotway-agent computer-use enable` turns it back on)", computer.ErrUnavailable)
		}
		if needsGrant && !computerUseGranted(ctx) {
			return nil, computer.ErrComputerUseDisabled
		}
		if _, ok := desktopScope(ctx); !ok {
			v.revokePresentation()
			return nil, errors.New("remote desktop calls require a verified actor")
		}
		if _, err := policy.Global(); err != nil {
			v.revokePresentation()
			return nil, errors.New("desktop policy is unavailable")
		}
		// Serialize desktop work. In particular, concurrent input cannot
		// interrupt a native down/up pair or interleave text with a click.
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case v.calls <- struct{}{}:
			defer func() { <-v.calls }()
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if needsGrant && (computerUseBlocked() || !computerUseGranted(ctx)) {
			return nil, computer.ErrComputerUseDisabled
		}
		// FR-045: the owner's local shell-surface policy applies to every
		// scoped capture made for this call (default masked).
		ctx = computer.WithShellSurfaces(ctx, computerUseShowShell())
		return v.withControlIndicator(ctx, name, args, handler)
	}
}

func desktopScope(ctx context.Context) (desktopActor, bool) {
	meta := engine.ExecutionMetaFromContext(ctx)
	return desktopActor{device: meta.DeviceID, actor: meta.Actor}, meta.DeviceID == "" || strings.TrimSpace(meta.Actor) != ""
}

type screenCaptureOptions struct {
	format  string
	maxEdge int
}

func parseScreenCaptureOptions(args map[string]any) (screenCaptureOptions, error) {
	opts := screenCaptureOptions{format: "png"}
	if args == nil {
		return opts, nil
	}
	if raw, exists := args["format"]; exists {
		format, ok := raw.(string)
		if !ok || (format != "png" && format != "jpeg") {
			return opts, errors.New("format must be png or jpeg")
		}
		opts.format = format
	}
	if _, exists := args["max_edge"]; exists {
		maxEdge, err := desktopInteger(args, "max_edge")
		if err != nil || maxEdge < 128 || maxEdge > 4096 {
			return opts, errors.New("max_edge must be an integer from 128 to 4096")
		}
		opts.maxEdge = maxEdge
	}
	return opts, nil
}

func (v *visionRuntime) capture(ctx context.Context, region *image.Rectangle) (*desktopFrame, error) {
	return v.captureWithOptions(ctx, region, screenCaptureOptions{format: "png"})
}

func (v *visionRuntime) captureWithOptions(ctx context.Context, region *image.Rectangle, opts screenCaptureOptions) (*desktopFrame, error) {
	capturedAt := time.Now()
	scoped := v.scoped(ctx)
	var generation uint64
	if scoped {
		generation = v.scopes.Generation()
	}
	var report computer.CaptureReport
	im, err := v.capturePixels(computer.WithCaptureReport(ctx, &report), region, false)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.format == "" {
		opts.format = "png"
	}
	bounds := im.Bounds()
	dw, dh := targetSize(bounds.Dx(), bounds.Dy(), opts.maxEdge)
	if dw != bounds.Dx() || dh != bounds.Dy() {
		im = resizeArea(im, dw, dh)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, mime, err := encodeDesktopImage(im, opts.format, 80)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	payload := base64.StdEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(payload))
	frame := &desktopFrame{
		data: payload, hash: hex.EncodeToString(sum[:8]), capturedAt: capturedAt, epoch: v.epoch,
		width: dw, height: dh, bytes: len(raw), mime: mime, health: newPixelHealth(report, im),
	}
	if region != nil {
		frame.space = newCoordinateSpace(*region, frame.width, frame.height, v.epoch)
	} else if desktop := v.virtualDesktopRect(ctx); !desktop.Empty() {
		frame.space = newCoordinateSpace(desktop, frame.width, frame.height, v.epoch)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scoped && generation != v.scopes.Generation() {
		return nil, computer.ErrScopeDenied
	}
	if owner, ok := desktopScope(ctx); !scoped && region == nil && ok {
		v.frame, v.frameOwner = frame, owner
	}
	return frame, nil
}

func desktopImageResult(frame *desktopFrame, source string) map[string]any {
	capturedAt := frame.capturedAt.UTC().Format(time.RFC3339Nano)
	result := map[string]any{
		"captured_at": capturedAt, "hash": frame.hash, "source": source,
		"state_epoch": frame.epoch, "age_ms": max(int64(0), time.Since(frame.capturedAt).Milliseconds()),
	}
	if frame.space != nil {
		result["coordinate_space"] = frame.space.toMap()
	}
	if frame.health != nil {
		result["pixel_health"] = frame.health.toMap()
	}
	mime := frame.mime
	if mime == "" {
		mime = "image/png"
	}
	// Preserve the frozen desktop_use v1 structured response. Standalone
	// screenshot tools expose payload metadata so callers can budget vision
	// bytes without decoding the image.
	if source != "desktop-use" {
		result["mime"] = mime
		result["bytes"] = frame.bytes
		result["image_width"] = frame.width
		result["image_height"] = frame.height
	}
	metadata, _ := json.Marshal(result)
	return map[string]any{
		"content": []any{
			map[string]any{"type": "image", "data": frame.data, "mimeType": mime},
			map[string]any{"type": "text", "text": string(metadata)},
		},
		"structuredContent": result,
	}
}

// virtualDesktopRect is the union of active display bounds, or empty.
func (v *visionRuntime) virtualDesktopRect(ctx context.Context) image.Rectangle {
	displays, err := v.backend.Displays(ctx)
	if err != nil {
		return image.Rectangle{}
	}
	var desktop image.Rectangle
	for _, d := range displays {
		b := image.Rect(d.X, d.Y, d.X+d.Width, d.Y+d.Height)
		if b.Empty() {
			continue
		}
		if desktop.Empty() {
			desktop = b
		} else {
			desktop = desktop.Union(b)
		}
	}
	return desktop
}

func (v *visionRuntime) screenCapture(ctx context.Context, _ map[string]any) (any, error) {
	frame, err := v.capture(ctx, nil)
	if err != nil {
		return nil, err
	}
	return desktopImageResult(frame, "fresh"), nil
}

func desktopInteger(args map[string]any, key string) (int, error) {
	value := args[key]
	switch n := value.(type) {
	case int:
		if n >= math.MinInt32 && n <= math.MaxInt32 {
			return n, nil
		}
	case float64:
		if n >= math.MinInt32 && n <= math.MaxInt32 && n == math.Trunc(n) {
			return int(n), nil
		}
	case json.Number:
		if i, err := n.Int64(); err == nil && i >= math.MinInt32 && i <= math.MaxInt32 {
			return int(i), nil
		}
	}
	return 0, fmt.Errorf("%s must be a signed 32-bit integer", key)
}

func desktopPoint(args map[string]any) (image.Point, error) {
	x, err := desktopInteger(args, "x")
	if err != nil {
		return image.Point{}, err
	}
	y, err := desktopInteger(args, "y")
	return image.Pt(x, y), err
}

func (v *visionRuntime) screenCaptureRegion(ctx context.Context, args map[string]any) (any, error) {
	point, err := desktopPoint(args)
	if err != nil {
		return nil, err
	}
	w, err := desktopInteger(args, "width")
	if err != nil {
		return nil, err
	}
	h, err := desktopInteger(args, "height")
	if err != nil {
		return nil, err
	}
	if w < 1 || h < 1 || w > 8192 || h > 8192 || w*h > computer.MaxCapturePixels ||
		int64(point.X)+int64(w) > math.MaxInt32 || int64(point.Y)+int64(h) > math.MaxInt32 {
		return nil, errors.New("capture region is outside supported size")
	}
	opts, err := parseScreenCaptureOptions(args)
	if err != nil {
		return nil, err
	}
	rect := image.Rectangle{Min: point, Max: point.Add(image.Pt(w, h))}
	frame, err := v.captureWithOptions(ctx, &rect, opts)
	if err != nil {
		return nil, err
	}
	return desktopImageResult(frame, "fresh-region"), nil
}

const (
	maxDesktopCacheAge  = 30 * time.Second
	maxDesktopWatchIdle = 30 * time.Minute
	maxDesktopWatches   = 32
)

func (v *visionRuntime) screenGetLatest(ctx context.Context, args map[string]any) (any, error) {
	if v.scoped(ctx) {
		return v.screenCapture(ctx, args)
	}
	owner, ok := desktopScope(ctx)
	if !ok {
		return v.screenCapture(ctx, args)
	}
	frame := v.frame
	now := time.Now()
	cacheAge := maxDesktopCacheAge
	if watch, watching := v.watches[owner]; watching {
		if now.Sub(watch.lastPoll) >= maxDesktopWatchIdle {
			delete(v.watches, owner)
		} else {
			cacheAge = watch.interval
			watch.lastPoll = now
			v.watches[owner] = watch
		}
	}
	hit := frame != nil && owner == v.frameOwner && now.Sub(frame.capturedAt) < cacheAge
	if hit {
		if err := v.backend.CheckCaptureSession(ctx); err != nil {
			v.frame = nil
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return desktopImageResult(frame, "cache"), nil
	}
	return v.screenCapture(ctx, args)
}

func (v *visionRuntime) screenWatchChanges(ctx context.Context, args map[string]any) (any, error) {
	enabled := true
	if setting, exists := args["enabled"]; exists {
		var ok bool
		enabled, ok = setting.(bool)
		if !ok {
			return nil, errors.New("enabled must be a boolean")
		}
	}
	interval := max(400, min(intArg(args, "interval_ms", 800), 5000))
	owner, ok := desktopScope(ctx)
	if !ok {
		return nil, errors.New("desktop monitoring requires a verified actor")
	}
	if !enabled {
		delete(v.watches, owner)
		return desktopResult("Desktop change watcher disabled", map[string]any{"enabled": false, "interval_ms": nil}), nil
	}
	if err := v.backend.CheckCaptureSession(ctx); err != nil {
		return nil, err
	}
	now := time.Now()
	for actor, watch := range v.watches {
		if now.Sub(watch.lastPoll) >= maxDesktopWatchIdle {
			delete(v.watches, actor)
		}
	}
	if _, exists := v.watches[owner]; !exists && len(v.watches) >= maxDesktopWatches {
		return nil, errors.New("desktop watch limit reached")
	}
	v.watches[owner] = desktopWatch{interval: time.Duration(interval) * time.Millisecond, lastPoll: now}
	return desktopResult("Desktop change watcher enabled for screen.get_latest polling", map[string]any{"enabled": true, "interval_ms": interval}), nil
}

func desktopResult(text string, metadata any) map[string]any {
	response := textResult(text)
	response["structuredContent"] = metadata
	return response
}

func (v *visionRuntime) screenGetActiveWindow(ctx context.Context, _ map[string]any) (any, error) {
	info, err := v.backend.ActiveWindow(ctx)
	if err != nil {
		return nil, err
	}
	if v.scoped(ctx) {
		safe := scopeSafeWindow(info, v.checkScope(ctx, info) == nil)
		safe["scope_enforcement"] = true
		raw, err := json.Marshal(safe)
		if err != nil {
			return nil, err
		}
		return desktopResult(string(raw), safe), nil
	}
	raw, err := json.Marshal(info)
	if err != nil {
		return nil, err
	}
	return desktopResult(string(raw), info), nil
}

func (v *visionRuntime) screenGetDisplays(ctx context.Context, _ map[string]any) (any, error) {
	displays, err := v.backend.Displays(ctx)
	if err != nil {
		return nil, err
	}
	value := map[string]any{"displays": displays}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return desktopResult(string(raw), value), nil
}

// invalidateFrame is called before input dispatch, including input that may fail
// after partially reaching the OS. All callers hold the vision guard.
func (v *visionRuntime) invalidateFrame() {
	v.frame = nil
	v.epoch++
}

func (v *visionRuntime) desktopClick(ctx context.Context, args map[string]any) (any, error) {
	p, err := desktopPoint(args)
	if err != nil {
		return nil, err
	}
	button := optString(args, "button", "left")
	if button != "left" && button != "right" {
		return nil, errors.New("button must be left or right")
	}
	double, _ := args["double"].(bool)
	ctx, err = v.rawInputContext(ctx, &p)
	if err != nil {
		return nil, err
	}
	v.invalidateFrame()
	if err := v.backend.Click(ctx, p, button, double); err != nil {
		return nil, err
	}
	return desktopResult("Click completed", map[string]any{"x": p.X, "y": p.Y, "button": button, "double": double, "state_epoch": v.epoch}), nil
}

func (v *visionRuntime) desktopType(ctx context.Context, args map[string]any) (any, error) {
	value, err := strArg(args, "text")
	if err != nil {
		return nil, err
	}
	count := utf8.RuneCountInString(value)
	if count > 4000 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return nil, errors.New("text must contain 1-4000 valid Unicode characters without NUL")
	}
	interval := max(0, min(intArg(args, "interval_ms", 0), 250))
	ctx, err = v.rawInputContext(ctx, nil)
	if err != nil {
		return nil, err
	}
	target, targetErr := v.backend.ActiveWindow(ctx)
	v.invalidateFrame()
	if err := v.backend.Type(ctx, value, time.Duration(interval)*time.Millisecond); err != nil {
		return nil, err
	}
	state := map[string]any{"characters": count, "interval_ms": interval, "state_epoch": v.epoch}
	if targetErr == nil && windowsConsole(target.ProcessName) {
		state["text_delivery"] = "unverified"
		return desktopResult("Text dispatched to a console, acceptance unverified. Read the prompt before continuing and do not retype.", state), nil
	}
	return desktopResult("Text entered", state), nil
}

func (v *visionRuntime) readDesktopClipboard(ctx context.Context, _ map[string]any) (any, error) {
	if v.scoped(ctx) {
		return nil, fmt.Errorf("%w: clipboard contents have no verified application scope", computer.ErrScopeDenied)
	}
	text, err := v.backend.ReadClipboard(ctx)
	if err != nil {
		return nil, err
	}
	return desktopResult(text, map[string]any{"text": text}), nil
}

func (v *visionRuntime) writeDesktopClipboard(ctx context.Context, args map[string]any) (any, error) {
	text, ok := args["text"].(string)
	if !ok || len(text) > computer.MaxClipboardBytes || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return nil, errors.New("clipboard text must be valid UTF-8, at most 64 KiB, without NUL")
	}
	ctx, err := v.rawInputContext(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := v.backend.WriteClipboard(ctx, text); err != nil {
		return nil, err
	}
	return desktopResult("Clipboard updated", map[string]any{"bytes": len(text)}), nil
}
