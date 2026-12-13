package tools

import (
	"context"
	"testing"

	"dotway.dev/agent/internal/computer"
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
