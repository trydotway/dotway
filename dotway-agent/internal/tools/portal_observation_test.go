package tools

import (
	"context"
	"image"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

type portalMarkBackend struct {
	goldenBackend
	marked *bool
}

func (b portalMarkBackend) CheckCaptureSession(ctx context.Context) error {
	if computer.PortalDisplayObservation(ctx) {
		*b.marked = true
	}
	return computer.ErrConsentRequired
}

// Only screen_capture may lead to the system's screen share dialog. Any other
// desktop tool would open it again and again, or claim more than one picture.
func TestOnlyScreenCaptureMayAskThePortal(t *testing.T) {
	marked := false
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err := registerVisionRuntime(registry, &visionRuntime{
		backend: portalMarkBackend{marked: &marked}, blocked: func() bool { return false }, indicator: &goldenIndicator{},
	}); err != nil {
		t.Fatal(err)
	}
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "fixture-owner", DeviceID: "fixture-device", ComputerUse: true})
	for name, args := range map[string]map[string]any{
		"screen.capture":        {},
		"screen.get_latest":     {},
		"screen.watch_changes":  {},
		"screen.capture_region": {"x": 0, "y": 0, "width": 10, "height": 10},
		"desktop.capabilities":  {},
		"desktop.find_elements": {},
		"desktop.click":         {"x": 1, "y": 1},
		"desktop.type":          {"text": "x"},
		"desktop.use":           {"actions": []any{map[string]any{"type": "observe"}}},
	} {
		marked = false
		_, _ = registry.Call(ctx, name, args)
		if want := name == "screen.capture"; marked != want {
			t.Errorf("%s: asks the portal=%v, want %v", name, marked, want)
		}
	}
}

type slowConsentBackend struct {
	goldenBackend
	taken *time.Time
}

func (b slowConsentBackend) Capture(ctx context.Context, _ *image.Rectangle) (image.Image, error) {
	time.Sleep(80 * time.Millisecond) // the person answers a dialog
	*b.taken = time.Now()
	computer.ReportCapture(ctx, computer.CaptureReport{At: *b.taken})
	return image.NewRGBA(image.Rect(0, 0, 1, 1)), nil
}

// A picture taken after the person answered is not as old as the question.
func TestCaptureTimeIsTheTimeOfThePicture(t *testing.T) {
	var taken time.Time
	v := &visionRuntime{backend: slowConsentBackend{taken: &taken}}
	frame, err := v.capture(t.Context(), nil)
	if err != nil || !frame.capturedAt.Equal(taken) {
		t.Fatalf("captured_at=%v taken=%v err=%v", frame, taken, err)
	}
	v.backend = goldenBackend{}
	before := time.Now()
	if frame, err = v.capture(t.Context(), nil); err != nil || frame.capturedAt.Before(before) {
		t.Fatalf("a backend that does not wait: %v %v", frame, err)
	}
}
