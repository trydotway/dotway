package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/contracts"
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
	profile       string
	codec         *desktopCodecSelection
	space         *coordinateSpace
	health        *pixelHealth
	binding       desktopObservationBinding
	bound         bool
}

func (v *visionRuntime) inputBackend() computer.Backend {
	if v != nil && v.udr != nil {
		_, input := v.udr.UDRFeatures()
		if input {
			return v.udr
		}
	}
	return v.backend
}

type desktopActor struct {
	device string
	actor  string
}

type desktopObservationBinding struct {
	owner      desktopActor
	revision   int64
	generation uint64
	session    <-chan struct{}
}

type desktopWatch struct {
	interval time.Duration
	lastPoll time.Time
	cancel   context.CancelFunc
	frame    *desktopFrame
	options  screenCaptureOptions
	binding  desktopObservationBinding
	bound    bool
}

type visionRuntime struct {
	readable      sync.Map // see fieldWatch
	standby       standbyPool
	sessions      taskSessions
	prompts       badgePromptState
	permission    screenPermission
	shares        computer.ScreenShares // where the system asks which screen may be seen
	inputs        computer.InputShares  // and whether mouse and keyboard may be used
	portal        portalView
	desk          *ScreenPermissionDesk
	permissionLog func(outcome string, details map[string]any)
	blocked       func() bool
	backend       computer.Backend
	indicator     computer.ControlIndicator
	udr           *computer.UDRAdapter
	udrState      udrFeatureState
	scopes        desktopGrants
	legacyDesktop bool
	calls         chan struct{}
	localStop     func()
	taskContexts  *TaskContextRegistry
	stateRevision func() int64
	epoch         uint64 // Local input generation; it does not track external user or application changes.

	captureOnce sync.Once
	captureSlot chan struct{}

	watchMu    sync.Mutex
	frameOwner desktopActor
	frame      *desktopFrame
	watches    map[desktopActor]*desktopWatch
	space      *spaceRecord // geometry of the latest contract-v2 observation
	controls   *controlList // the numbers of the last list of controls
	semantic   *semanticBatch

	actMu       sync.Mutex // desktop.act (Spec 014)
	act         *actView
	actTimer    *time.Timer
	actPlatform string // tests only
}

// deviceGrant authorizes every controllable application once the device
// owner has turned on Computer Use in the Dotway Portal. The Gateway asserts
// that grant on each request frame; guard refuses desktop work without it.
// Uncontrollable windows (Dotway itself, sign-in and consent, password managers,
// programs with more rights than the Agent, unidentified windows and, except on
// Windows, the desktop shell) stay masked and refused by checkScope.
type deviceGrant struct{}

func (deviceGrant) Allows(scopeID string) bool { return scopeID != "" }
func (deviceGrant) Generation() uint64         { return 0 }

func registerVision(r *engine.Registry, ctx context.Context, stateDir string) {
	registerVisionWithTaskContext(r, ctx, stateDir, nil)
}

func registerVisionWithTaskContext(r *engine.Registry, ctx context.Context, _ string, taskContexts *TaskContextRegistry) {
	legacy := os.Getenv("DOTWAY_LEGACY_DESKTOP_USE") == "1"
	native := computer.New()
	// The badge and its Stop belong to the native backend even when the display
	// runtime wraps it.
	indicator, _ := native.(computer.ControlIndicator)
	shares, _ := native.(computer.ScreenShares)
	inputs, _ := native.(computer.InputShares)
	backend, udrAdapter, udr := desktopBackendForSession(ctx, native)
	if ctx != nil {
		mode := "device_grant"
		if computerUseBlocked() {
			mode = "blocked_locally"
		} else if legacy {
			mode = "legacy_opt_in"
		}
		if manager, err := policy.Global(); err == nil {
			manager.Audit(policy.DesktopModeEvent, "success", map[string]any{
				"scope_mode":            mode,
				"udr_capture_requested": udr.CaptureRequested,
				"udr_capture_active":    udr.CaptureActive,
				"udr_input_requested":   udr.InputRequested,
				"udr_input_active":      udr.InputActive,
			})
		}
	}
	vision := &visionRuntime{
		backend: backend, udr: udrAdapter, udrState: udr, indicator: indicator, shares: shares, inputs: inputs,
		scopes: deviceGrant{}, legacyDesktop: legacy, blocked: computerUseBlocked, taskContexts: taskContexts,
		permissionLog: auditScreenPermission,
	}
	if shares != nil {
		vision.desk = screenPermissionDesk(ctx)
	}
	if registerVisionRuntime(r, vision) == nil && vision.desk != nil {
		go vision.followPermissionDesk(ctx)
	}
}

// computerUseBlocked is the local mirror/fence for the one per-device
// Computer Use state. Before migration, policy preserves the legacy block.
func computerUseBlocked() bool {
	return !policy.ComputerUseEnabled()
}

func (v *visionRuntime) computerUseBlocked() bool {
	if v != nil && v.blocked != nil {
		return v.blocked()
	}
	return computerUseBlocked()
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
	vision.watches = make(map[desktopActor]*desktopWatch)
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
		"desktop.ask_user":         vision.askBadgeUser,
		"desktop.ask_user_status":  vision.badgeUserStatus,
		"desktop.ask_user_cancel":  vision.badgeUserCancel,
		"desktop.capabilities":     vision.desktopCapabilities,
		"desktop.find_elements":    vision.desktopFindElements,
		"desktop.read_value":       vision.desktopReadValue,
		"desktop.type":             vision.desktopType,
		"desktop.read_clipboard":   vision.readDesktopClipboard,
		"desktop.write_clipboard":  vision.writeDesktopClipboard,
	}
	if desktopActEnabled() {
		handlers["desktop.act"] = vision.desktopAct
	}
	if !contracts.BadgePromptEnabled() {
		delete(handlers, "desktop.ask_user")
		delete(handlers, "desktop.ask_user_status")
		delete(handlers, "desktop.ask_user_cancel")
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
	_, _ = policy.SetLocalComputerUseState(false, "local_stop")
	if manager, err := policy.Global(); err == nil {
		manager.Audit(policy.DesktopModeEvent, "refused", map[string]any{"reason": "local_stop"})
	}
}

func desktopControlMode(name string, args map[string]any) (computer.ControlMode, bool) {
	switch name {
	case "screen.capture", "screen.capture_region", "screen.get_latest", "screen.watch_changes",
		"desktop.find_elements", "desktop.read_value", "desktop.read_clipboard":
		return computer.ControlObserving, true
	case "desktop.click", "desktop.type", "desktop.write_clipboard":
		return computer.ControlControlling, true
	case "desktop.act":
		raw, _ := args["steps"].([]any)
		for _, item := range raw {
			step, _ := item.(map[string]any)
			if kind, _ := step["action"].(string); kind != "wait" && kind != "zoom" {
				return computer.ControlControlling, true
			}
		}
		return computer.ControlObserving, true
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
	if !active {
		return handler(ctx, args)
	}
	ctx = v.workContext(ctx, name, args)
	if v.indicator == nil {
		if err := v.keepLit(ctx); err != nil {
			return nil, err
		}
		return handler(ctx, args)
	}
	// Do not flash or create an inaccessible overlay for a locked, detached or
	// otherwise unavailable desktop. The native preflight is read-only.
	if err := v.backend.CheckCaptureSession(ctx); err != nil {
		v.revokePresentation()
		return nil, err
	}
	if err := v.keepLit(ctx); err != nil {
		v.revokePresentation()
		return nil, err
	}
	key := v.presentationKey(ctx)
	lease, err := v.beginPresentation(withTaskLabel(ctx, name, args), key, mode)
	if err != nil {
		return nil, fmt.Errorf("%w: Dotway Agent indicator could not be shown", errors.Join(computer.ErrUnavailable, err))
	}
	controlled, cancel := context.WithCancelCause(computer.WithCaptureCurtain(ctx, lease))
	defer cancel(context.Canceled)
	released := false
	defer func() {
		if !released {
			if v.taskContexts != nil {
				v.taskContexts.RetireLease(lease, "call_cleanup")
			}
			_ = lease.Close()
		}
	}()
	stop := func() {
		cancel(computer.ErrLocalStop)
		// Persist the local authorization fence before any retained pixels can
		// become eligible again. Watch zeroization follows immediately; both
		// happen before any WAN acknowledgement.
		if v.localStop != nil {
			v.localStop()
		}
		if v.taskContexts != nil {
			v.taskContexts.RetireAll("local_stop")
		}
		v.stopAllWatches()
		v.endSessions("the person pressed Stop")
		v.dropScreenPermission(context.WithoutCancel(ctx))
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
		if v.taskContexts != nil {
			v.taskContexts.RetireLease(lease, "call_finished")
		}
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

// keepLit wakes the display and keeps it on. On a sleeping display programs do
// not paint, so pictures would show an old state, and input would hit something
// nobody can see.
func (v *visionRuntime) keepLit(ctx context.Context) error {
	keeper, ok := v.backend.(computer.DisplayKeeper)
	if !ok || v.backend.CheckCaptureSession(ctx) != nil {
		return nil // the tool itself reports a locked desktop
	}
	woken, err := keeper.KeepDisplayOn(ctx)
	if err != nil || !woken {
		return err
	}
	v.invalidateFrame()
	return v.backend.CheckCaptureSession(ctx) // Windows may ask for the sign-in now
}

func (v *visionRuntime) guard(handler engine.Handler, name string, needsGrant bool) engine.Handler {
	return func(ctx context.Context, args map[string]any) (any, error) {
		if v.backend == nil {
			return nil, fmt.Errorf("%w: no native computer-use adapter for this platform", computer.ErrUnavailable)
		}
		if name != "desktop.capabilities" {
			defer workOnDesktop()()
		}
		blocked := v.computerUseBlocked()
		if !computerUseGranted(ctx) || blocked {
			v.revokePresentation()
			v.endSessions("Computer Use was turned off")
			v.cancelBadgePrompt()
			v.dropScreenPermission(ctx)
		}
		if needsGrant && blocked {
			return nil, fmt.Errorf("%w: Computer Use is off for this device; the owner must re-enable it in the Dotway Portal or Desktop App", computer.ErrUnavailable)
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
		if v.promptWaiting() && name != "desktop.ask_user" && name != "desktop.ask_user_status" && name != "desktop.ask_user_cancel" {
			return nil, errors.New("USER_INPUT_PENDING: wait for the local badge answer")
		}
		portal := v.portalCall(ctx, name)
		if !portal && name != "desktop.capabilities" && name != "desktop.ask_user_status" && name != "desktop.ask_user_cancel" && v.permissionPending() {
			return nil, permissionError(v.pendingKind(), permissionAsking, nil)
		}
		if step := sessionStep(name, args); step != nil {
			// A player that waits must not keep the other one from moving. The
			// session takes the slot below itself, for each move and look.
			return v.desktopSession(computer.WithShellSurfaces(ctx, computerUseShowShell()), step)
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
		if needsGrant && (v.computerUseBlocked() || !computerUseGranted(ctx)) {
			return nil, computer.ErrComputerUseDisabled
		}
		if v.promptWaiting() && name != "desktop.ask_user" && name != "desktop.ask_user_status" && name != "desktop.ask_user_cancel" {
			return nil, errors.New("USER_INPUT_PENDING: wait for the local badge answer")
		}
		// FR-045: the owner's local shell-surface policy applies to every
		// scoped capture made for this call (default masked).
		ctx = computer.WithShellSurfaces(computer.WithAgentIdentity(ctx, agentOf(ctx)), computerUseShowShell())
		if portal || name == "screen.capture" {
			// Only these calls may lead to the system's own screen share dialog,
			// once per call. Watching or looking around would open it again
			// and again.
			ctx = computer.WithPortalDisplayObservation(ctx)
		}
		if name == "desktop.ask_user" {
			// On Wayland a question needs an unlocked desktop, not the consent
			// for a capture. The mark opens neither capture nor input.
			ctx = computer.WithLocalQuestion(ctx)
		}
		if portal && name == "desktop.use" {
			return v.portalUse(computer.WithPortalInput(ctx), args)
		}
		if portal || name == "screen.capture" {
			return v.withScreenPermission(ctx, func(ctx context.Context) (any, error) {
				return v.withControlIndicator(ctx, name, args, handler)
			})
		}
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
	quality int
	auto    desktopAutoPolicy
}

func parseScreenCaptureOptions(args map[string]any) (screenCaptureOptions, error) {
	opts := screenCaptureOptions{format: "webp", maxEdge: 1280, quality: 75}
	if args == nil {
		return opts, nil
	}
	if raw, exists := args["format"]; exists {
		format, ok := raw.(string)
		if !ok || (format != "png" && format != "jpeg" && format != "webp" && format != "auto") {
			return opts, errors.New("format must be auto, png, jpeg or webp")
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
	if _, exists := args["quality"]; exists {
		quality, err := desktopInteger(args, "quality")
		if err != nil || quality < 1 || quality > 100 {
			return opts, errors.New("quality must be an integer from 1 to 100")
		}
		opts.quality = quality
	}
	var err error
	if opts.auto, err = parseDesktopAutoPolicy(args, opts.format); err != nil {
		return opts, err
	}
	return opts, nil
}

func (v *visionRuntime) capture(ctx context.Context, region *image.Rectangle) (*desktopFrame, error) {
	return v.captureWithOptions(ctx, region, screenCaptureOptions{format: "png", quality: 80}, nil)
}

func (v *visionRuntime) captureWithOptions(ctx context.Context, region *image.Rectangle, opts screenCaptureOptions, previous *desktopFrame) (*desktopFrame, error) {
	release, err := v.acquireCaptureSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return v.captureWithOptionsHeld(ctx, region, opts, previous)
}

const standaloneCaptureBound = 1200 * time.Millisecond

// captureStandalone serves screen_capture and screen_capture_region. It looks
// again for a short time while windows open, close or move. It sends no input
// and reports every other error at once.
func (v *visionRuntime) captureStandalone(ctx context.Context, region *image.Rectangle, opts screenCaptureOptions) (*desktopFrame, error) {
	deadline := time.Now().Add(standaloneCaptureBound)
	for {
		frame, err := v.captureWithOptions(ctx, region, opts, nil)
		if err == nil || !errors.Is(err, computer.ErrWindowChanging) || time.Now().After(deadline) {
			return frame, err
		}
		if sleepCtx(ctx, 80*time.Millisecond) != nil {
			return nil, err
		}
	}
}

func (v *visionRuntime) captureWithOptionsHeld(ctx context.Context, region *image.Rectangle, opts screenCaptureOptions, previous *desktopFrame) (*desktopFrame, error) {
	capturedAt := time.Now()
	scoped := v.scoped(ctx) && !fullDisplayCapture(ctx)
	var generation uint64
	if scoped {
		generation = v.scopes.Generation()
	}
	var report computer.CaptureReport
	im, err := v.capturePixels(computer.WithCaptureReport(ctx, &report), region, false)
	if err != nil {
		return nil, err
	}
	if !report.At.IsZero() {
		capturedAt = report.At
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.format == "" {
		opts.format = "png"
	}
	if opts.quality <= 0 {
		opts.quality = 75
	}
	whole := im
	bounds := im.Bounds()
	dw, dh := targetSize(bounds.Dx(), bounds.Dy(), opts.maxEdge)
	if dw != bounds.Dx() || dh != bounds.Dy() {
		im = resizeArea(im, dw, dh)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	selection, err := resolveDesktopCodec(im, opts.format, opts.quality, opts.auto)
	if err != nil {
		return nil, err
	}
	profile := selection.profileKey()
	fingerprint := fingerprintDesktopImage(im)
	health := newPixelHealth(report, im)
	var space *coordinateSpace
	if region != nil {
		space = newCoordinateSpace(*region, dw, dh, v.epoch)
	} else if !report.Display.Empty() {
		space = newCoordinateSpace(report.Display, dw, dh, v.epoch)
	} else if desktop := v.virtualDesktopRect(ctx); !desktop.Empty() {
		space = newCoordinateSpace(desktop, dw, dh, v.epoch)
	}
	if previous != nil && previous.hash == fingerprint && previous.width == dw && previous.height == dh &&
		previous.profile == profile {
		frame := *previous
		frame.capturedAt = capturedAt
		frame.epoch = v.epoch
		frame.health = health
		frame.space = space
		return &frame, nil
	}
	raw, mime, err := encodeDesktopImageResolved(ctx, im, selection, nil)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	payload := base64.StdEncoding.EncodeToString(raw)
	frame := &desktopFrame{
		data: payload, hash: fingerprint, capturedAt: capturedAt, epoch: v.epoch,
		width: dw, height: dh, bytes: len(raw), mime: mime, profile: profile, codec: selection, health: health, space: space,
	}
	if scoped && generation != v.scopes.Generation() {
		return nil, computer.ErrScopeDenied
	}
	if !report.Display.Empty() {
		shown := report.Display
		if region != nil {
			shown = *region
		}
		v.sawPart(ctx, whole, report.Display, shown, space)
	}
	if owner, ok := desktopScope(ctx); !scoped && region == nil && ok {
		v.watchMu.Lock()
		v.frame, v.frameOwner = frame, owner
		v.watchMu.Unlock()
	}
	return frame, nil
}

func mimeForDesktopFormat(format string) string {
	switch format {
	case "webp":
		return "image/webp"
	case "jpeg":
		return "image/jpeg"
	default:
		return "image/png"
	}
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
	if selection := frame.codec.toMap(); selection != nil {
		result["codec_selection"] = selection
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

func (v *visionRuntime) screenCapture(ctx context.Context, args map[string]any) (any, error) {
	opts, err := parseScreenCaptureOptions(args)
	if err != nil {
		return nil, err
	}
	ctx = withFullDisplayCapture(ctx)
	frame, err := v.captureStandalone(ctx, nil, opts)
	if err != nil {
		return nil, err
	}
	return desktopImageResult(frame, "fresh-full"), nil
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
	if v.portalCall(ctx, "screen.capture_region") {
		// A part of the display that the person shared: nothing else is read.
		ctx = withFullDisplayCapture(ctx)
	}
	frame, err := v.captureStandalone(ctx, &rect, opts)
	if err != nil {
		return nil, err
	}
	return desktopImageResult(frame, "fresh-region"), nil
}

const (
	maxDesktopCacheAge  = 30 * time.Second
	maxDesktopWatchIdle = 30 * time.Second
	maxDesktopWatches   = 32
	watchStatePoll      = 150 * time.Millisecond
)

func (v *visionRuntime) stopAllWatches() {
	computer.HideAgentPointers()
	v.dropActView()
	v.watchMu.Lock()
	defer v.watchMu.Unlock()
	for actor, watch := range v.watches {
		if watch != nil && watch.cancel != nil {
			watch.cancel()
		}
		delete(v.watches, actor)
	}
	v.frame = nil
	v.frameOwner = desktopActor{}
}

func (v *visionRuntime) stopWatch(owner desktopActor) {
	v.stopWatchIf(owner, nil)
}

func (v *visionRuntime) stopWatchIf(owner desktopActor, expected *desktopWatch) {
	v.watchMu.Lock()
	defer v.watchMu.Unlock()
	watch := v.watches[owner]
	if expected != nil && watch != expected {
		return
	}
	if watch != nil && watch.cancel != nil {
		watch.cancel()
	}
	delete(v.watches, owner)
	if v.frameOwner == owner {
		v.frame = nil
		v.frameOwner = desktopActor{}
	}
}

func currentComputerUseRevision() int64 {
	state, ok, err := policy.ReadComputerUseState()
	if err != nil || !ok {
		return 0
	}
	return state.Revision
}

func (v *visionRuntime) computerUseRevision() int64 {
	if v != nil && v.stateRevision != nil {
		return v.stateRevision()
	}
	return currentComputerUseRevision()
}

var errDesktopObservationAuthorizationChanged = errors.New("desktop observation authorization changed; discard cached pixels and retry with current state")

func (v *visionRuntime) captureCoordinator() chan struct{} {
	v.captureOnce.Do(func() {
		v.captureSlot = make(chan struct{}, 1)
	})
	return v.captureSlot
}

func (v *visionRuntime) acquireCaptureSlot(ctx context.Context) (func(), error) {
	slot := v.captureCoordinator()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	}
}

func (v *visionRuntime) tryAcquireCaptureSlot() (func(), bool) {
	slot := v.captureCoordinator()
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, true
	default:
		return nil, false
	}
}

func (v *visionRuntime) observationBinding(ctx context.Context) (desktopObservationBinding, bool, error) {
	meta := engine.ExecutionMetaFromContext(ctx)
	tracked := meta.DeviceID != "" || meta.Actor != "" || meta.SessionDone != nil || meta.ComputerUse
	if !tracked {
		return desktopObservationBinding{}, false, nil
	}
	owner := desktopActor{device: meta.DeviceID, actor: strings.TrimSpace(meta.Actor)}
	if owner.device == "" || owner.actor == "" {
		return desktopObservationBinding{}, true, errors.New("desktop observation requires a verified actor and device")
	}
	if meta.SessionDone == nil {
		return desktopObservationBinding{}, true, errors.New("retained desktop observation requires a current session lease")
	}
	if v.computerUseBlocked() || !meta.ComputerUse {
		return desktopObservationBinding{}, true, computer.ErrComputerUseDisabled
	}
	if meta.SessionDone != nil && signalled(meta.SessionDone) {
		return desktopObservationBinding{}, true, computer.ErrComputerUseDisabled
	}
	var generation uint64
	if v.scopes != nil {
		generation = v.scopes.Generation()
	}
	return desktopObservationBinding{
		owner: owner, revision: v.computerUseRevision(), generation: generation, session: meta.SessionDone,
	}, true, nil
}

func sameObservationBinding(a, b desktopObservationBinding) bool {
	return a.owner == b.owner && a.revision == b.revision && a.generation == b.generation && a.session == b.session
}

func (v *visionRuntime) observationBindingCurrent(ctx context.Context, want desktopObservationBinding, wantBound bool) error {
	got, gotBound, err := v.observationBinding(ctx)
	if err != nil {
		return err
	}
	if gotBound != wantBound || wantBound && !sameObservationBinding(got, want) {
		return errDesktopObservationAuthorizationChanged
	}
	return nil
}

func bindDesktopFrame(frame *desktopFrame, binding desktopObservationBinding, bound bool) *desktopFrame {
	if frame == nil {
		return nil
	}
	frame.binding, frame.bound = binding, bound
	return frame
}

func (v *visionRuntime) screenGetLatest(ctx context.Context, args map[string]any) (any, error) {
	owner, ok := desktopScope(ctx)
	if !ok {
		return v.screenCapture(ctx, args)
	}
	release, err := v.acquireCaptureSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	// Re-evaluate authorization only after entering the shared capture
	// coordinator. If a watcher capture was in flight, get_latest waits for it,
	// then observes the frame/state it actually produced instead of queueing a
	// second overlapping capture based on a stale pre-wait snapshot.
	binding, bound, err := v.observationBinding(ctx)
	if err != nil {
		v.stopWatch(owner)
		return nil, err
	}
	if err := v.backend.CheckCaptureSession(ctx); err != nil {
		v.stopWatch(owner)
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	now := time.Now()
	v.watchMu.Lock()
	watch := v.watches[owner]
	if watch != nil && (watch.bound != bound || bound && !sameObservationBinding(watch.binding, binding)) {
		if watch.cancel != nil {
			watch.cancel()
		}
		delete(v.watches, owner)
		if v.frameOwner == owner {
			v.frame, v.frameOwner = nil, desktopActor{}
		}
		watch = nil
	}
	if watch != nil {
		watch.lastPoll = now
	}
	var frame *desktopFrame
	maxAge := maxDesktopCacheAge
	source := "cache"
	if watch != nil && watch.frame != nil {
		copyFrame := *watch.frame
		frame = &copyFrame
		maxAge = watch.interval + 500*time.Millisecond
		source = "watch"
	} else if v.frame != nil && v.frameOwner == owner {
		copyFrame := *v.frame
		frame = &copyFrame
	}
	if frame != nil && (frame.bound != bound || bound && !sameObservationBinding(frame.binding, binding)) {
		frame = nil
		if v.frameOwner == owner {
			v.frame, v.frameOwner = nil, desktopActor{}
		}
	}
	v.watchMu.Unlock()

	if frame != nil && now.Sub(frame.capturedAt) <= maxAge {
		if err := v.observationBindingCurrent(ctx, binding, bound); err != nil {
			v.stopWatch(owner)
			return nil, err
		}
		return desktopImageResult(frame, source), nil
	}

	if watch != nil {
		captureCtx := withFullDisplayCapture(ctx)
		fresh, err := v.captureWithOptionsHeld(captureCtx, nil, watch.options, frame)
		if err != nil {
			v.stopWatch(owner)
			return nil, err
		}
		if err := v.observationBindingCurrent(ctx, binding, bound); err != nil {
			v.stopWatch(owner)
			return nil, err
		}
		bindDesktopFrame(fresh, binding, bound)
		v.watchMu.Lock()
		if v.watches[owner] != watch || watch.bound != bound || bound && !sameObservationBinding(watch.binding, binding) {
			v.watchMu.Unlock()
			v.stopWatch(owner)
			return nil, errDesktopObservationAuthorizationChanged
		}
		watch.frame = fresh
		watch.lastPoll = time.Now()
		v.frame, v.frameOwner = fresh, owner
		v.watchMu.Unlock()
		return desktopImageResult(fresh, "fresh-watch"), nil
	}

	opts, err := parseScreenCaptureOptions(args)
	if err != nil {
		return nil, err
	}
	captureCtx := withFullDisplayCapture(ctx)
	fresh, err := v.captureWithOptionsHeld(captureCtx, nil, opts, nil)
	if err != nil {
		return nil, err
	}
	if err := v.observationBindingCurrent(ctx, binding, bound); err != nil {
		return nil, err
	}
	bindDesktopFrame(fresh, binding, bound)
	v.watchMu.Lock()
	v.frame, v.frameOwner = fresh, owner
	v.watchMu.Unlock()
	return desktopImageResult(fresh, "fresh-full"), nil
}

func (v *visionRuntime) runDesktopWatch(ctx context.Context, owner desktopActor, watch *desktopWatch, meta engine.ExecutionMeta) {
	captureTicker := time.NewTicker(watch.interval)
	stateTicker := time.NewTicker(watchStatePoll)
	defer captureTicker.Stop()
	defer stateTicker.Stop()
	defer v.stopWatchIf(owner, watch)
	captureCtx := engine.WithExecutionMeta(ctx, meta)
	captureCtx = withFullDisplayCapture(captureCtx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-meta.SessionDone:
			return
		case <-stateTicker.C:
			if err := v.observationBindingCurrent(captureCtx, watch.binding, watch.bound); err != nil {
				return
			}
			v.watchMu.Lock()
			idle := time.Since(watch.lastPoll) >= maxDesktopWatchIdle
			current := v.watches[owner] == watch
			v.watchMu.Unlock()
			if !current || idle {
				return
			}
		case <-captureTicker.C:
			// Watch ticks are opportunistic. If another desktop operation or
			// capture already owns the coordinator, skip this tick instead of
			// queueing work; the next ticker event observes the newest state.
			select {
			case <-ctx.Done():
				return
			case v.calls <- struct{}{}:
			default:
				continue
			}
			if err := v.observationBindingCurrent(captureCtx, watch.binding, watch.bound); err != nil {
				<-v.calls
				return
			}
			v.watchMu.Lock()
			previous := watch.frame
			current := v.watches[owner] == watch
			v.watchMu.Unlock()
			if !current {
				<-v.calls
				return
			}
			releaseCapture, acquired := v.tryAcquireCaptureSlot()
			if !acquired {
				<-v.calls
				continue
			}
			frame, err := v.captureWithOptionsHeld(captureCtx, nil, watch.options, previous)
			releaseCapture()
			<-v.calls
			if err != nil {
				return
			}
			if err := v.observationBindingCurrent(captureCtx, watch.binding, watch.bound); err != nil {
				return
			}
			bindDesktopFrame(frame, watch.binding, watch.bound)
			v.watchMu.Lock()
			if v.watches[owner] == watch {
				watch.frame = frame
				v.frame, v.frameOwner = frame, owner
			}
			v.watchMu.Unlock()
		}
	}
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
	interval := max(400, min(intArg(args, "interval_ms", 3000), 5000))
	owner, ok := desktopScope(ctx)
	if !ok {
		return nil, errors.New("desktop monitoring requires a verified actor")
	}
	if !enabled {
		v.stopWatch(owner)
		return desktopResult("Desktop change watcher disabled", map[string]any{"enabled": false, "interval_ms": nil}), nil
	}
	if err := v.backend.CheckCaptureSession(ctx); err != nil {
		return nil, err
	}
	binding, bound, err := v.observationBinding(ctx)
	if err != nil {
		return nil, err
	}
	if !bound {
		return nil, errors.New("desktop monitoring requires a current Computer Use grant")
	}
	opts, err := parseScreenCaptureOptions(args)
	if err != nil {
		return nil, err
	}
	meta := engine.ExecutionMetaFromContext(ctx)
	now := time.Now()
	watchCtx, cancel := context.WithCancel(context.Background())
	if meta.SessionDone != nil {
		// The watcher listens to SessionDone separately; keep a cancellable
		// context free of request deadlines.
	}
	watch := &desktopWatch{
		interval: time.Duration(interval) * time.Millisecond, lastPoll: now,
		cancel: cancel, options: opts, binding: binding, bound: bound,
	}
	v.watchMu.Lock()
	for actor, existing := range v.watches {
		if existing != nil && now.Sub(existing.lastPoll) >= maxDesktopWatchIdle {
			if existing.cancel != nil {
				existing.cancel()
			}
			delete(v.watches, actor)
		}
	}
	if previous := v.watches[owner]; previous != nil && previous.cancel != nil {
		previous.cancel()
	}
	if _, exists := v.watches[owner]; !exists && len(v.watches) >= maxDesktopWatches {
		v.watchMu.Unlock()
		cancel()
		return nil, errors.New("desktop watch limit reached")
	}
	v.watches[owner] = watch
	v.watchMu.Unlock()

	captureCtx := engine.WithExecutionMeta(ctx, meta)
	captureCtx = withFullDisplayCapture(captureCtx)
	frame, err := v.captureWithOptions(captureCtx, nil, opts, nil)
	if err != nil {
		v.stopWatch(owner)
		return nil, err
	}
	if err := v.observationBindingCurrent(captureCtx, binding, bound); err != nil {
		v.stopWatch(owner)
		return nil, err
	}
	bindDesktopFrame(frame, binding, bound)
	v.watchMu.Lock()
	if v.watches[owner] != watch || watch.bound != bound || !sameObservationBinding(watch.binding, binding) {
		v.watchMu.Unlock()
		v.stopWatch(owner)
		return nil, errDesktopObservationAuthorizationChanged
	}
	watch.frame = frame
	v.frame, v.frameOwner = frame, owner
	v.watchMu.Unlock()
	go v.runDesktopWatch(watchCtx, owner, watch, meta)
	return desktopResult("Desktop change watcher enabled with bounded periodic capture", map[string]any{
		"enabled": true, "interval_ms": interval, "format": opts.format,
		"max_edge": opts.maxEdge, "quality": opts.quality, "frame_hash": frame.hash,
	}), nil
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
	v.watchMu.Lock()
	v.frame = nil
	for _, watch := range v.watches {
		if watch != nil {
			watch.frame = nil
		}
	}
	v.watchMu.Unlock()
	if v.udr != nil {
		v.udr.InvalidateObservation()
	}
	v.epoch++
}

// invalidateInputFrame clears the externally visible observation cache before
// dispatch while preserving the UDR FrameID just long enough for the selected
// UDR input primitive to validate and consume it. The adapter invalidates that
// FrameID itself after any completed or outcome-unknown effect.
func (v *visionRuntime) invalidateInputFrame() {
	v.watchMu.Lock()
	v.frame = nil
	for _, watch := range v.watches {
		if watch != nil {
			watch.frame = nil
		}
	}
	v.watchMu.Unlock()
	if v.udr != nil {
		_, input := v.udr.UDRFeatures()
		if !input {
			v.udr.InvalidateObservation()
		}
	}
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
	v.invalidateInputFrame()
	if err := v.inputBackend().Click(ctx, p, button, double); err != nil {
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
	v.invalidateInputFrame()
	if err := v.inputBackend().Type(ctx, value, time.Duration(interval)*time.Millisecond); err != nil {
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
