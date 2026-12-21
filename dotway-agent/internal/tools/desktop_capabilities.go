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
		"golden_control": false, "local_stop": false,
	}
	if _, ok := v.backend.(computer.ControlIndicator); ok {
		state["golden_control"] = true
		state["local_stop"] = true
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
		if state["damage_signal"] == "none" {
			state["damage_signal"] = "hash"
		}
		if reporter, ok := v.backend.(computer.SemanticAvailabilityReporter); ok {
			semantic = semantic && reporter.SemanticAvailable(ctx)
		}
		state["semantic"] = semantic && masking
		// Semantic invoke is exposed only after native qualification (T902).
		_, invoke := v.backend.(computer.SemanticInvoker)
		state["semantic_invoke"] = invoke && semantic && masking
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	return desktopResult(string(raw), state), nil
}
