package desktop

import (
	"encoding/json"
	"testing"
)

func TestPublicValuesAreSerializationSafe(t *testing.T) {
	values := []any{
		Target{ID: "opaque", Kind: TargetDisplay, Bounds: Rect{X: -10, Y: 20, Width: 100, Height: 50}, Scale: Scale{X: 1.25, Y: 1.25}},
		CaptureRequest{RequestID: "r", Target: "opaque", Output: Output{Format: FormatPNG, MaxWidth: 640}},
		InputReceipt{RequestID: "a", ActionID: "opaque-action", Phase: DispatchBlockedBeforeSend, Category: CategoryInputUnavailable},
		Capabilities{Platform: "test", Architecture: "test", SessionState: SessionUnavailable},
	}
	for _, v := range values {
		b, err := json.Marshal(v)
		if err != nil || len(b) == 0 {
			t.Fatalf("marshal %T: %v", v, err)
		}
	}
}
