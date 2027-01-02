package tools

import (
	"context"
	"encoding/json"
	"runtime"

	"dotway.dev/agent/internal/computer"
)

func (v *visionRuntime) desktopCapabilities(ctx context.Context, _ map[string]any) (any, error) {
	_, masking := v.backend.(computer.ScopedDesktop)
	_, keys := v.backend.(computer.Keyer)
	_, drag := v.backend.(computer.Drawer)
	_, semantic := v.backend.(computer.SemanticReader)
	mode := "device_grant"
	if v.legacyDesktop {
		mode = "legacy_opt_in"
	}
	granted := computerUseGranted(ctx)
	state := map[string]any{
		"scope_mode": mode, "contract_2_scope_enforcement": true,
		"capture_backend": "none", "damage_signal": "none",
		"masking": false, "keys": false, "drag": false, "semantic": false, "semantic_invoke": false, "available": false,
		"device_grant": granted, "blocked_locally": computerUseBlocked(),
		"shell_surfaces": computer.ShellSurfacesMasked,
		"click_by_text":  false, "control_list": false, "press": false, "golden_control": false, "local_stop": false,
		"udr_capture_requested": v.udrState.CaptureRequested,
		"udr_capture_active":    v.udrState.CaptureActive,
		"udr_input_requested":   v.udrState.InputRequested,
		"udr_input_active":      v.udrState.InputActive,
	}
	_, indicator := v.backend.(computer.ControlIndicator)
	if indicator || v.indicator != nil {
		state["golden_control"] = true
		state["local_stop"] = true
	}
	if v.udrState.Reason != "" {
		state["udr_reason"] = v.udrState.Reason
	}
	if v.udr != nil {
		if caps, err := v.udr.RuntimeCapabilities(ctx); err == nil {
			state["udr_display_ready"] = caps.DisplayReady
			state["udr_display_backend"] = caps.DisplayBackend
			state["udr_input_ready"] = caps.InputReady
			state["udr_input_backend"] = caps.InputBackend
			state["udr_session_state"] = caps.SessionState
		}
	}
	if computerUseShowShell() {
		state["shell_surfaces"] = computer.ShellSurfacesVisible
	}
	if reporter, ok := v.backend.(computer.ConsentStatusReporter); ok {
		consent := reporter.ConsentStatus(ctx)
		if consent.Platform != "" {
			state["consent_platform"] = consent.Platform
			state["consent_state"] = consent.State
			state["portal_screencast"] = consent.ScreenCapturePortal
			state["portal_remote_desktop"] = consent.InputPortal
			if consent.Reason != "" {
				state["consent_reason"] = consent.Reason
			}
		}
	}
	if permission := v.screenPermissionStatus(ctx); permission != nil {
		state["screen_permission"] = permission
	}
	if permission := v.inputPermissionStatus(ctx); permission != nil {
		state["input_permission"] = permission
	}
	if v.portalCapabilities(ctx, state, granted) {
		raw, err := json.Marshal(state)
		if err != nil {
			return nil, err
		}
		return desktopResult(string(raw), state), nil
	}
	if computerUseBlocked() {
		state["code"], state["reason"] = "UNAVAILABLE", "Computer Use is turned off locally on this device"
	} else if !granted {
		state["code"], state["reason"] = "COMPUTER_USE_DISABLED", "the device owner can turn on Computer Use for this device in the Dotway Portal"
	} else if err := v.backend.CheckCaptureSession(ctx); err != nil {
		state["code"], state["reason"] = desktopScopeCode(err, "UNAVAILABLE"), err.Error()
	} else if !masking && !v.legacyDesktop {
		state["code"], state["reason"] = "UNAVAILABLE", "scoped capture and input are unavailable on this platform"
	} else {
		switch runtime.GOOS {
		case "windows":
			state["capture_backend"] = "printwindow"
			if reporter, ok := v.backend.(computer.CaptureFeatureReporter); ok {
				_, damage := reporter.CaptureFeatures(ctx)
				if damage != "" && damage != "none" {
					state["damage_signal"] = damage
				}
			}
			if v.legacyDesktop {
				state["legacy_capture_backend"] = "gdi"
			}
		case "linux":
			state["capture_backend"] = "xgetimage"
			if reporter, ok := v.backend.(computer.CaptureFeatureReporter); ok {
				capture, damage := reporter.CaptureFeatures(ctx)
				if capture != "" && capture != "none" {
					state["capture_backend"] = capture
				}
				if damage != "" && damage != "none" {
					state["damage_signal"] = damage
				}
			}
		case "darwin":
			state["capture_backend"] = "cgwindow"
			if reporter, ok := v.backend.(computer.CaptureFeatureReporter); ok {
				capture, damage := reporter.CaptureFeatures(ctx)
				if capture != "" && capture != "none" {
					state["capture_backend"] = capture
				}
				if damage != "" && damage != "none" {
					state["damage_signal"] = damage
				}
			}
		}
		state["available"], state["masking"], state["keys"], state["drag"] = true, masking, keys, drag
		describeInputScope(v.backend, state)
		if state["damage_signal"] == "none" {
			state["damage_signal"] = "hash"
		}
		if reporter, ok := v.backend.(computer.SemanticAvailabilityReporter); ok {
			semantic = semantic && reporter.SemanticAvailable(ctx)
		}
		state["semantic"] = semantic && masking
		_, finder := v.backend.(computer.ControlFinder)
		_, presser := v.backend.(computer.ControlPresser)
		state["click_by_text"], state["control_list"], state["press"] = finder, finder, finder && presser
		// Semantic invoke is exposed only after native qualification (T902).
		_, invoke := v.backend.(computer.SemanticInvoker)
		state["semantic_invoke"] = invoke && semantic && masking
		v.describeDesktop(ctx, state)
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	return desktopResult(string(raw), state), nil
}

// describeInputScope reports what the operating system lets input reach. A
// backend that could send keys is no answer when the system drops them.
func describeInputScope(backend any, state map[string]any) {
	reporter, ok := backend.(computer.InputScopeReporter)
	if !ok {
		return
	}
	scope := reporter.InputScope()
	state["input_scope"] = scope
	switch scope {
	case computer.ControlAllApps:
	case computer.ControlChosenApps:
		state["input_scope_note"] = "macOS lets Dotway Agent control only the apps that the person chose; input to any other app answers CONSENT_REQUIRED"
	default:
		state["keys"], state["drag"] = false, false
		state["input_scope_note"] = "macOS does not let Dotway Agent use the mouse and keyboard; the person at the Mac can allow it in Settings > Permissions"
	}
}

// describeDesktop adds what screen_get_displays and screen_get_active_window
// answer, under the same rules, so that a session starts with one call. A part
// that cannot be read is left out: the capabilities themselves still hold.
func (v *visionRuntime) describeDesktop(ctx context.Context, state map[string]any) {
	if displays, err := v.backend.Displays(ctx); err == nil {
		state["displays"] = numberedDisplays(displays) // display 1 is the first
	}
	_, state["move_window"] = v.backend.(computer.WindowPlacer)
	_, state["background"] = v.backend.(computer.WindowFinder)
	window, err := v.backend.ActiveWindow(ctx)
	if err != nil {
		return
	}
	if v.scoped(ctx) {
		state["active_window"] = scopeSafeWindow(window, v.checkScope(ctx, window) == nil)
		return
	}
	state["active_window"] = window
}
