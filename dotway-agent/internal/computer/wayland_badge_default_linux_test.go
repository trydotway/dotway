//go:build linux && !android && !(cgo && pipewire)

package computer

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// The static build (npm, headless) has nothing for Wayland and says what has.
func TestWaylandStaysOutOfTheStaticBuild(t *testing.T) {
	t.Setenv("DOTWAY_BADGE_PROMPT_ENABLED", "1")
	screen, remote := uint32(5), uint32(2)
	waylandPortalFixture(t, &screen, &remote)
	d, err := NewPromptDecision(goodPrompt(), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	marked := WithLocalQuestion(t.Context())
	if lease, err := (x11{}).BeginControl(marked, ControlIndicatorRequest{Mode: ControlObserving, Prompt: d}); lease != nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("lease=%v err=%v", lease, err)
	}
	if err := (x11{}).CheckCaptureSession(marked); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), ".deb") || !strings.Contains(err.Error(), "Xorg") {
		t.Fatalf("session check: %v", err)
	}
	ctx := WithPortalInput(WithPortalDisplayObservation(t.Context()))
	if img, err := (x11{}).Capture(ctx, nil); img != nil || !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "Xorg") {
		t.Fatalf("capture img=%v err=%v", img, err)
	}
	if (x11{}).ScreenShareRoute(ctx) || (x11{}).InputShareRoute(ctx) {
		t.Fatal("a build without the frame reader opens a route")
	}
}
