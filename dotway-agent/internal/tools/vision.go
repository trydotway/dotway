package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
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
	mime          string
	mode          string
	space         *coordinateSpace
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
	backend       computer.Backend
	scopes        desktopGrants
	legacyDesktop bool
	calls         chan struct{}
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
		backend: computer.New(), scopes: deviceGrant{}, legacyDesktop: legacy,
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
		if err := r.Register(name, vision.guard(handler, name != "desktop.capabilities")); err != nil {
			return err
		}
	}
	return nil
}

func (v *visionRuntime) guard(handler engine.Handler, needsGrant bool) engine.Handler {
	return func(ctx context.Context, args map[string]any) (any, error) {
		if v.backend == nil {
			return nil, fmt.Errorf("%w: no native computer-use adapter for this platform", computer.ErrUnavailable)
		}
		if needsGrant && computerUseBlocked() {
			return nil, fmt.Errorf("%w: Computer Use is turned off locally on this device (`dotway-agent computer-use enable` turns it back on)", computer.ErrUnavailable)
		}
		if needsGrant && !computerUseGranted(ctx) {
			return nil, computer.ErrComputerUseDisabled
		}
		if _, ok := desktopScope(ctx); !ok {
			return nil, errors.New("remote desktop calls require a verified actor")
		}
		if _, err := policy.Global(); err != nil {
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
		// FR-045: the owner's local shell-surface policy applies to every
		// scoped capture made for this call (default masked).
		ctx = computer.WithShellSurfaces(ctx, computerUseShowShell())
		return handler(ctx, args)
	}
}

func desktopScope(ctx context.Context) (desktopActor, bool) {
	meta := engine.ExecutionMetaFromContext(ctx)
	return desktopActor{device: meta.DeviceID, actor: meta.Actor}, meta.DeviceID == "" || strings.TrimSpace(meta.Actor) != ""
}

func (v *visionRuntime) capture(ctx context.Context, region *image.Rectangle) (*desktopFrame, error) {
	capturedAt := time.Now()
	scoped := v.scoped(ctx)
	var generation uint64
	if scoped {
		generation = v.scopes.Generation()
	}
	im, err := v.capturePixels(ctx, region, false)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, im); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	payload := base64.StdEncoding.EncodeToString(pngBytes.Bytes())
	sum := sha256.Sum256([]byte(payload))
	bounds := im.Bounds()
	frame := &desktopFrame{
		data: payload, hash: hex.EncodeToString(sum[:8]), capturedAt: capturedAt, epoch: v.epoch,
		width: bounds.Dx(), height: bounds.Dy(),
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
	mime := frame.mime
	if mime == "" {
		mime = "image/png"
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
	rect := image.Rectangle{Min: point, Max: point.Add(image.Pt(w, h))}
	frame, err := v.capture(ctx, &rect)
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
	v.invalidateFrame()
	if err := v.backend.Type(ctx, value, time.Duration(interval)*time.Millisecond); err != nil {
		return nil, err
	}
	return desktopResult("Text entered", map[string]any{"characters": count, "interval_ms": interval, "state_epoch": v.epoch}), nil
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
