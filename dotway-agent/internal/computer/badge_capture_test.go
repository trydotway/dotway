package computer

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

func TestHideBadgeNeverCostsTheScreenshot(t *testing.T) {
	changing := fmt.Errorf("%w: synthetic", ErrWindowChanging)
	for _, tc := range []struct {
		name    string
		results []error
		calls   int
	}{
		{"clean", []error{nil}, 1},
		{"settles", []error{changing, nil}, 2},
		{"keeps moving", []error{changing, changing, changing}, 2},
		{"cannot render", []error{errors.New("PrintWindow failed")}, 1},
	} {
		calls := 0
		if err := hideBadge(t.Context(), func(context.Context) error { calls++; return tc.results[calls-1] }); err != nil || calls != tc.calls {
			t.Fatalf("%s: calls=%d err=%v", tc.name, calls, err)
		}
	}
	// A hung application behind the badge.
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		hung := func(ctx context.Context) error { <-ctx.Done(); return changing }
		if err := hideBadge(t.Context(), hung); err != nil || time.Since(started) != badgePatchBound {
			t.Fatalf("err=%v after %s", err, time.Since(started))
		}
		// The caller's own cancellation is still reported.
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(100*time.Millisecond, cancel)
		if err := hideBadge(ctx, hung); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}
