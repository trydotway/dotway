package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"sort"
	"strings"
	"sync"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/desktopruntime"
)

type captureBridgeTarget struct {
	display *computer.Display
	window  *computer.Window
	portal  computer.PortalCaptureGrant
}

func (t captureBridgeTarget) kind() string {
	if t.window != nil {
		return "window"
	}
	return "display"
}

type computerCaptureWorkerBackend struct {
	desktop computer.Backend
	native  computer.NativeCapturer
	scoped  computer.ScopedDesktop
	portal  computer.PortalCapturer

	mu          sync.Mutex
	topologyGen uint64
	// fingerprints holds the last seen geometry per target kind. A query for
	// one kind says nothing about the others and must not invalidate them.
	fingerprints map[string]string
	targets      map[string]captureBridgeTarget
	closed       bool
}

func newNativeCaptureWorkerBackend() desktopruntime.CaptureWorkerBackend {
	return newComputerCaptureWorkerBackend(computer.New())
}

func newComputerCaptureWorkerBackend(backend computer.Backend) *computerCaptureWorkerBackend {
	b := &computerCaptureWorkerBackend{
		desktop: backend, topologyGen: 1, targets: make(map[string]captureBridgeTarget),
		fingerprints: make(map[string]string),
	}
	if native, ok := backend.(computer.NativeCapturer); ok {
		b.native = native
	}
	if scoped, ok := backend.(computer.ScopedDesktop); ok {
		b.scoped = scoped
	}
	if portal, ok := backend.(computer.PortalCapturer); ok {
		b.portal = portal
	}
	return b
}

func (b *computerCaptureWorkerBackend) Probe(ctx context.Context) (desktopruntime.WorkerProbe, error) {
	if b == nil || b.desktop == nil {
		return desktopruntime.WorkerProbe{
			Backend: "computer", Ready: false, Consent: "unknown",
			Reason: "native desktop backend is unavailable on this platform",
		}, nil
	}
	consent := "unknown"
	if reporter, ok := b.desktop.(computer.ConsentStatusReporter); ok {
		status := reporter.ConsentStatus(ctx)
		if strings.TrimSpace(status.State) != "" {
			consent = status.State
		}
	}
	if err := b.desktop.CheckCaptureSession(ctx); err != nil {
		return desktopruntime.WorkerProbe{
			Backend: "computer", Ready: false, Consent: consent, Reason: safeCaptureReason(err),
		}, nil
	}
	if b.native == nil {
		return desktopruntime.WorkerProbe{
			Backend: "computer", Ready: false, Consent: consent,
			Reason: "native-resolution capture is unavailable",
		}, nil
	}
	backend := "computer"
	if reporter, ok := b.desktop.(computer.DisplayCaptureBackendReporter); ok {
		if selected := strings.TrimSpace(reporter.DisplayCaptureBackend(ctx)); selected != "" {
			backend = selected
		}
	}
	return desktopruntime.WorkerProbe{
		Backend: backend, Ready: true, Consent: consent,
	}, nil
}

func safeCaptureReason(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 256 {
		msg = msg[:256]
	}
	return msg
}

func (b *computerCaptureWorkerBackend) Enumerate(ctx context.Context, req desktopruntime.WorkerEnumerateRequest) ([]desktopruntime.WorkerNativeTarget, error) {
	if b == nil || b.desktop == nil {
		return nil, &desktopruntime.Error{Category: "BACKEND_UNAVAILABLE", Message: "native capture backend unavailable"}
	}
	allowKinds := map[string]bool{}
	for _, kind := range req.Kinds {
		allowKinds[kind] = true
	}
	want := func(kind string) bool { return len(allowKinds) == 0 || allowKinds[kind] }

	type candidate struct {
		key    string
		target desktopruntime.WorkerNativeTarget
		state  captureBridgeTarget
	}
	candidates := make([]candidate, 0, 4)

	portalMode := false
	if reporter, ok := b.desktop.(computer.ConsentStatusReporter); ok {
		status := reporter.ConsentStatus(ctx)
		portalMode = strings.EqualFold(status.Platform, "wayland")
	}
	if portalMode {
		if b.portal == nil {
			return nil, &desktopruntime.Error{Category: "BACKEND_UNAVAILABLE", Message: "Wayland portal capture backend unavailable"}
		}
		if want("display") {
			grant, err := b.portal.OpenPortalCapture(ctx)
			if err != nil {
				return nil, mapComputerCaptureError(err)
			}
			portalTarget := grant.Target()
			if portalTarget.Kind != "display" || portalTarget.ID == "" ||
				portalTarget.Bounds.Width <= 0 || portalTarget.Bounds.Height <= 0 {
				_ = grant.Close(ctx)
				return nil, &desktopruntime.Error{Category: "FRAME_INVALID", Message: "Wayland portal returned invalid target metadata"}
			}
			key := "portal:" + portalTarget.ID
			candidates = append(candidates, candidate{
				key: key,
				target: desktopruntime.WorkerNativeTarget{
					NativeID: key, Kind: "display",
					Bounds: desktopruntime.Rect{
						X: portalTarget.Bounds.X, Y: portalTarget.Bounds.Y,
						Width: portalTarget.Bounds.Width, Height: portalTarget.Bounds.Height,
					},
					Primary: true, ScaleX: 1, ScaleY: 1,
					TopologyGeneration: 1, Label: "Authorized Wayland Display",
				},
				state: captureBridgeTarget{portal: grant},
			})
		}
	} else {
		if b.native == nil {
			return nil, &desktopruntime.Error{Category: "BACKEND_UNAVAILABLE", Message: "native-resolution capture backend unavailable"}
		}
		if err := b.desktop.CheckCaptureSession(ctx); err != nil {
			return nil, mapComputerCaptureError(err)
		}
		displays, err := b.desktop.Displays(ctx)
		if err != nil {
			return nil, mapComputerCaptureError(err)
		}
		if want("display") {
			for i := range displays {
				display := displays[i]
				if display.Width <= 0 || display.Height <= 0 {
					continue
				}
				key := "display:" + display.ID
				candidates = append(candidates, candidate{
					key: key,
					target: desktopruntime.WorkerNativeTarget{
						NativeID: key, Kind: "display",
						Bounds:  desktopruntime.Rect{X: display.X, Y: display.Y, Width: display.Width, Height: display.Height},
						Primary: display.Primary, ScaleX: 1, ScaleY: 1,
						TopologyGeneration: 1, Label: "Display",
					},
					state: captureBridgeTarget{display: &display},
				})
			}
		}
		if want("window") && b.scoped != nil {
			window, winErr := b.desktop.ActiveWindow(ctx)
			if winErr == nil && window.Controllable && !window.Elevated &&
				window.Width > 0 && window.Height > 0 && window.ScopeID != "" && window.WindowID != "" {
				key := "window:" + window.ScopeID + ":" + window.WindowID
				copyWindow := window
				candidates = append(candidates, candidate{
					key: key,
					target: desktopruntime.WorkerNativeTarget{
						NativeID: key, Kind: "window",
						Bounds: desktopruntime.Rect{X: window.X, Y: window.Y, Width: window.Width, Height: window.Height},
						ScaleX: 1, ScaleY: 1, TopologyGeneration: 1, Label: "Application Window",
					},
					state: captureBridgeTarget{window: &copyWindow},
				})
			}
		}
	}

	sort.Slice(candidates, func(i, j int) bool { return candidates[i].key < candidates[j].key })
	fingerprints := map[string]string{}
	for _, kind := range []string{"display", "window"} {
		if want(kind) {
			fingerprints[kind] = "none"
		}
	}
	for _, c := range candidates {
		fingerprints[c.target.Kind] += fmt.Sprintf(";%s:%d,%d,%d,%d", c.key,
			c.target.Bounds.X, c.target.Bounds.Y, c.target.Bounds.Width, c.target.Bounds.Height)
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		for _, c := range candidates {
			if c.state.portal != nil {
				_ = c.state.portal.Close(ctx)
			}
		}
		return nil, &desktopruntime.Error{Category: "SESSION_UNAVAILABLE", Message: "capture backend closed"}
	}
	changed := false
	for kind, fingerprint := range fingerprints {
		if previous, seen := b.fingerprints[kind]; seen && previous != fingerprint {
			changed = true
		}
		b.fingerprints[kind] = fingerprint
	}
	if changed {
		b.topologyGen++
		if b.topologyGen == 0 {
			b.topologyGen = 1
		}
	}
	oldTargets := make(map[string]captureBridgeTarget)
	kept := make(map[string]captureBridgeTarget, len(candidates))
	for key, state := range b.targets {
		if want(state.kind()) {
			oldTargets[key] = state
		} else {
			kept[key] = state
		}
	}
	b.targets = kept
	out := make([]desktopruntime.WorkerNativeTarget, 0, len(candidates))
	for _, c := range candidates {
		c.target.TopologyGeneration = b.topologyGen
		b.targets[c.key] = c.state
		out = append(out, c.target)
	}
	b.mu.Unlock()

	for _, state := range oldTargets {
		if state.portal != nil {
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = state.portal.Close(closeCtx)
			cancel()
		}
	}
	return out, nil
}

func rectFromRuntime(r desktopruntime.Rect) image.Rectangle {
	return image.Rect(r.X, r.Y, r.X+r.Width, r.Y+r.Height)
}

func rectWithin(outer, inner desktopruntime.Rect) bool {
	if outer.Width <= 0 || outer.Height <= 0 || inner.Width <= 0 || inner.Height <= 0 {
		return false
	}
	return inner.X >= outer.X && inner.Y >= outer.Y &&
		int64(inner.X)+int64(inner.Width) <= int64(outer.X)+int64(outer.Width) &&
		int64(inner.Y)+int64(inner.Height) <= int64(outer.Y)+int64(outer.Height)
}

func (b *computerCaptureWorkerBackend) Capture(ctx context.Context, target desktopruntime.WorkerNativeTarget, req desktopruntime.WorkerCaptureRequest) (desktopruntime.NativeFrame, error) {
	b.mu.Lock()
	state, ok := b.targets[target.NativeID]
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return desktopruntime.NativeFrame{}, &desktopruntime.Error{Category: "SESSION_UNAVAILABLE", Message: "capture backend closed"}
	}
	if !ok || target.TopologyGeneration == 0 {
		return desktopruntime.NativeFrame{}, &desktopruntime.Error{Category: "TARGET_CHANGED", Message: "native target is stale", Retryable: true}
	}
	captureRect := target.Bounds
	if req.Region != nil {
		if !rectWithin(target.Bounds, *req.Region) {
			return desktopruntime.NativeFrame{}, &desktopruntime.Error{Category: "INVALID_REQUEST", Message: "capture region is outside target"}
		}
		captureRect = *req.Region
	}

	var (
		img    image.Image
		report computer.NativeRouteReport
		err    error
	)
	switch target.Kind {
	case "display":
		if state.portal != nil {
			if req.Region != nil && *req.Region != target.Bounds {
				return desktopruntime.NativeFrame{}, &desktopruntime.Error{Category: "UNSUPPORTED_TARGET", Message: "Wayland portal target supports full-display capture only"}
			}
			report.Backend = "xdg_portal_pipewire"
			img, err = state.portal.Capture(ctx)
		} else {
			if state.display == nil || b.native == nil {
				return desktopruntime.NativeFrame{}, &desktopruntime.Error{Category: "BACKEND_UNAVAILABLE", Message: "native display capture unavailable"}
			}
			region := rectFromRuntime(captureRect)
			if reporter, ok := b.native.(computer.NativeCaptureReporter); ok {
				img, report, err = reporter.CaptureNativeReport(ctx, &region)
			} else {
				img, err = b.native.CaptureNative(ctx, &region)
				if named, ok := b.desktop.(computer.DisplayCaptureBackendReporter); ok {
					report.Backend = named.DisplayCaptureBackend(ctx)
				}
			}
		}
	case "window":
		if state.window == nil || b.scoped == nil {
			return desktopruntime.NativeFrame{}, &desktopruntime.Error{Category: "BACKEND_UNAVAILABLE", Message: "isolated window capture unavailable"}
		}
		expected := *state.window
		if guard, ok := b.desktop.(computer.CaptureProtectionReporter); ok {
			protected, guardErr := guard.WindowCaptureProtected(ctx, expected)
			if guardErr != nil {
				return desktopruntime.NativeFrame{}, mapComputerCaptureError(guardErr)
			}
			if protected {
				return desktopruntime.NativeFrame{}, mapComputerCaptureError(computer.ErrProtectedSurface)
			}
		}
		if named, ok := b.desktop.(computer.CaptureFeatureReporter); ok {
			report.Backend, _ = named.CaptureFeatures(ctx)
		}
		img, err = b.scoped.CaptureScoped(ctx, rectFromRuntime(captureRect), func(current computer.Window) bool {
			return !current.Elevated && current.Controllable &&
				current.ScopeID == expected.ScopeID && current.WindowID == expected.WindowID
		})
	default:
		return desktopruntime.NativeFrame{}, &desktopruntime.Error{Category: "UNSUPPORTED_TARGET", Message: "unsupported native target kind"}
	}
	if err != nil {
		return desktopruntime.NativeFrame{}, mapComputerCaptureError(err)
	}
	if err := ctx.Err(); err != nil {
		return desktopruntime.NativeFrame{}, mapComputerCaptureError(err)
	}
	if img == nil {
		return desktopruntime.NativeFrame{}, &desktopruntime.Error{Category: "FRAME_INVALID", Message: "native capture returned no image"}
	}
	bounds := img.Bounds()
	if bounds.Dx() != captureRect.Width || bounds.Dy() != captureRect.Height {
		if state.portal != nil {
			if rgba, ok := img.(*image.RGBA); ok {
				clear(rgba.Pix)
			}
		}
		return desktopruntime.NativeFrame{}, &desktopruntime.Error{
			Category: "FRAME_INVALID", Message: "native capture dimensions do not match requested physical bounds",
		}
	}
	rgba, owned := img.(*image.RGBA)
	if !owned || rgba.Rect.Min != (image.Point{}) || rgba.Stride != bounds.Dx()*4 || len(rgba.Pix) != rgba.Stride*bounds.Dy() {
		rgba = image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
		draw.Draw(rgba, rgba.Bounds(), img, bounds.Min, draw.Src)
	}
	return desktopruntime.NativeFrame{
		TargetID:           target.NativeID,
		SessionGeneration:  req.ExpectedSessionGen,
		TopologyGeneration: target.TopologyGeneration,
		Bounds:             captureRect,
		Width:              rgba.Bounds().Dx(), Height: rgba.Bounds().Dy(), Stride: rgba.Stride,
		Pixels: rgba.Pix, Format: desktopruntime.PixelRGBA8, ColorSpace: desktopruntime.ColorSRGB,
		Rotation: target.Rotation, CapturedAt: time.Now(), Initialized: true,
		Backend: report.Backend, FallbackReason: report.FallbackReason,
	}, nil
}

func closePortalTargets(targets map[string]captureBridgeTarget) {
	for _, state := range targets {
		if state.portal == nil {
			continue
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = state.portal.Close(closeCtx)
		cancel()
	}
}

func (b *computerCaptureWorkerBackend) Reset(context.Context, string) error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return &desktopruntime.Error{Category: "SESSION_UNAVAILABLE", Message: "capture backend closed"}
	}
	b.topologyGen++
	if b.topologyGen == 0 {
		b.topologyGen = 1
	}
	b.fingerprints = make(map[string]string)
	oldTargets := b.targets
	b.targets = make(map[string]captureBridgeTarget)
	b.mu.Unlock()
	closePortalTargets(oldTargets)
	if closer, ok := b.desktop.(computer.NativeCaptureCloser); ok {
		closer.CloseNativeCapture()
	}
	return nil
}

func (b *computerCaptureWorkerBackend) Close() error {
	b.mu.Lock()
	b.closed = true
	oldTargets := b.targets
	b.targets = make(map[string]captureBridgeTarget)
	b.mu.Unlock()
	closePortalTargets(oldTargets)
	if closer, ok := b.desktop.(computer.NativeCaptureCloser); ok {
		closer.CloseNativeCapture()
	}
	return nil
}

func mapComputerCaptureError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return &desktopruntime.Error{Category: "CANCELED", Message: "capture canceled", Cause: err}
	case errors.Is(err, context.DeadlineExceeded):
		return &desktopruntime.Error{Category: "DEADLINE_EXCEEDED", Message: "capture deadline exceeded", Retryable: true, Cause: err}
	case errors.Is(err, computer.ErrScopeDenied):
		return &desktopruntime.Error{Category: "SCOPE_DENIED", Message: "isolated capture scope denied", Cause: err}
	case errors.Is(err, computer.ErrProtectedSurface):
		return &desktopruntime.Error{Category: "PROTECTED_CONTENT", Message: "desktop session or target is protected", Cause: err}
	case errors.Is(err, computer.ErrUncontrollableWindow):
		return &desktopruntime.Error{Category: "PROTECTED_CONTENT", Message: "target is protected or uncontrollable", Cause: err}
	case errors.Is(err, computer.ErrWindowChanging):
		return &desktopruntime.Error{Category: "TARGET_CHANGED", Message: "target window changed", Retryable: true, Cause: err}
	case errors.Is(err, computer.ErrUnavailable):
		return &desktopruntime.Error{Category: "SESSION_UNAVAILABLE", Message: "desktop capture session unavailable", Retryable: true, Cause: err}
	default:
		return &desktopruntime.Error{Category: "BACKEND_FAILED", Message: "native capture backend failed", Cause: err}
	}
}
