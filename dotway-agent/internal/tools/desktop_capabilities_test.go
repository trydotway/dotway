package tools

import (
	"context"
	"testing"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

type consentCapabilitiesFixture struct {
	*scopedFixture
	status computer.ConsentStatus
}

func (f *consentCapabilitiesFixture) ConsentStatus(context.Context) computer.ConsentStatus {
	return f.status
}

func TestDesktopCapabilitiesPublishesLocalConsentStatusWithoutGrantingIt(t *testing.T) {
	v, base, _ := newScopedFixture()
	v.backend = &consentCapabilitiesFixture{
		scopedFixture: base,
		status: computer.ConsentStatus{
			Platform:            "wayland",
			State:               "consent_required",
			ScreenCapturePortal: true,
			InputPortal:         true,
			Reason:              "local fixture consent is required",
		},
	}

	result, err := v.desktopCapabilities(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	state := result.(map[string]any)["structuredContent"].(map[string]any)
	if state["consent_platform"] != "wayland" || state["consent_state"] != "consent_required" ||
		state["portal_screencast"] != true || state["portal_remote_desktop"] != true ||
		state["consent_reason"] != "local fixture consent is required" {
		t.Fatalf("consent status not published: %#v", state)
	}
	if state["device_grant"] != false || state["available"] != false ||
		state["code"] != "COMPUTER_USE_DISABLED" {
		t.Fatalf("consent status widened authorization: %#v", state)
	}
}

func TestDesktopCapabilitiesPublishesUDRFeatureStateWithoutChangingAuthorization(t *testing.T) {
	v, base, _ := newScopedFixture()
	v.backend = base
	v.udrState = udrFeatureState{
		CaptureRequested: true,
		InputRequested:   true,
		CaptureActive:    false,
		InputActive:      false,
		Reason:           "fixture unavailable",
	}
	result, err := v.desktopCapabilities(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	state := result.(map[string]any)["structuredContent"].(map[string]any)
	if state["udr_capture_requested"] != true || state["udr_input_requested"] != true ||
		state["udr_capture_active"] != false || state["udr_input_active"] != false ||
		state["udr_reason"] != "fixture unavailable" {
		t.Fatalf("UDR state missing: %#v", state)
	}
	if state["device_grant"] != false || state["available"] != false ||
		state["code"] != "COMPUTER_USE_DISABLED" {
		t.Fatalf("UDR capability reporting widened authorization: %#v", state)
	}
}

func TestDesktopCapabilitiesDescribesTheDesktopOnlyWithTheGrant(t *testing.T) {
	v, f, _ := newScopedFixture()
	f.window.Title = "private title"
	read := func(granted bool) map[string]any {
		t.Helper()
		ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "tester", DeviceID: "fixture", ComputerUse: granted})
		result, err := v.desktopCapabilities(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return result.(map[string]any)["structuredContent"].(map[string]any)
	}
	state := read(false)
	if state["displays"] != nil || state["active_window"] != nil {
		t.Fatalf("the desktop was described without the grant: %#v", state)
	}
	state = read(true)
	if displays, _ := state["displays"].([]computer.Display); len(displays) != 1 || state["active_window"] == nil {
		t.Fatalf("displays or window missing: %#v", state)
	}
	// The same rules as screen_get_active_window.
	want, err := v.screenGetActiveWindow(engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "tester", DeviceID: "fixture", ComputerUse: true}), nil)
	if err != nil {
		t.Fatal(err)
	}
	window, _ := state["active_window"].(map[string]any)
	if safe := want.(map[string]any)["structuredContent"].(map[string]any); window["title"] != safe["title"] {
		t.Fatalf("title differs from screen_get_active_window: %v, %v", window["title"], safe["title"])
	}
}
