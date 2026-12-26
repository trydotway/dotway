package desktop

import (
	"context"
	"fmt"
)

// ExampleOpen compiles the local-only runtime entry point without contacting
// Gateway or changing OS permissions. Auto mode may report native capture/input
// unavailable when no authorized local adapter has been integrated.
func ExampleOpen() {
	rt, err := Open(context.Background(), Options{})
	if err != nil {
		return
	}
	defer rt.Close()
	caps, _ := rt.Capabilities(context.Background())
	fmt.Println(caps.SessionState == SessionReady || caps.SessionState == SessionUnavailable)
	// Output: true
}

// ExampleOpen_syntheticCapture demonstrates a complete local capture with no
// Gateway, device enrollment, OS consent prompt or native desktop access.
func ExampleOpen_syntheticCapture() {
	ctx := context.Background()
	rt, err := Open(ctx, Options{Mode: ModeSynthetic})
	if err != nil {
		return
	}
	defer rt.Close()

	targets, err := rt.Targets(ctx, TargetQuery{Kinds: []TargetKind{TargetDisplay}, PrimaryOnly: true})
	if err != nil || len(targets) != 1 {
		return
	}
	frame, err := rt.Display().Capture(ctx, CaptureRequest{
		RequestID: "example-capture",
		Target:    targets[0].ID,
		Output:    Output{Format: FormatPNG, MaxWidth: 320, MaxHeight: 240},
	})
	if err != nil {
		return
	}
	fmt.Println(frame.Freshness, frame.Output.Width > 0, len(frame.Image.Bytes) > 0)
	// Output: fresh true true
}
