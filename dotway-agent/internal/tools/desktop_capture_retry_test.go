package tools

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"dotway.dev/agent/internal/computer"
)

// A window that opens or closes during a standalone screenshot must not turn
// into a tool error: looking again is safe because no input is sent.
func TestStandaloneCaptureWaitsForChangingWindows(t *testing.T) {
	region := map[string]any{"x": 0, "y": 0, "width": 64, "height": 48}
	synctest.Test(t, func(t *testing.T) {
		v, f := newStolenFocus(t)
		f.captureErrs = 2
		if _, err := v.screenCaptureRegion(t.Context(), region); err != nil || f.captureErrs != 0 {
			t.Fatalf("remaining=%d err=%v", f.captureErrs, err)
		}
		if f.keys != 0 || f.activations != 0 {
			t.Fatal("a retry sent input")
		}
		// A desktop that never settles is still reported, in bounded time.
		f.captureErrs = 1 << 20
		started := time.Now()
		_, err := v.screenCaptureRegion(t.Context(), region)
		if !errors.Is(err, computer.ErrWindowChanging) || time.Since(started) > 2*standaloneCaptureBound {
			t.Fatalf("err=%v after %s", err, time.Since(started))
		}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(100*time.Millisecond, cancel)
		started = time.Now()
		if _, err := v.screenCaptureRegion(ctx, region); err == nil || time.Since(started) > 200*time.Millisecond {
			t.Fatalf("cancellation ignored: err=%v after %s", err, time.Since(started))
		}
	})
}
