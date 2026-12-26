package computer

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestDisplayFallbackReasonNeverBypassesFinalFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		reason string
		retry  bool
	}{
		{"success", nil, "", false},
		{"unchanged display", fmt.Errorf("%w: %w", ErrUnavailable, errNoNewPresent), FallbackNoNewPresent, true},
		{"region spans outputs", fmt.Errorf("%w: %w", ErrUnavailable, errCaptureOutput), FallbackOutputUnavailable, true},
		{"backend unavailable", fmt.Errorf("%w: HRESULT", ErrUnavailable), FallbackBackendFailed, true},
		{"protected content", fmt.Errorf("%w: %w", ErrUnavailable, ErrProtectedSurface), "", false},
		{"secure desktop", errors.Join(ErrUnavailable, ErrUncontrollableWindow), "", false},
		{"scope denied", fmt.Errorf("%w: %w", ErrUnavailable, ErrScopeDenied), "", false},
		{"desktop changed", fmt.Errorf("%w: access lost", ErrWindowChanging), "", false},
		{"stopped", fmt.Errorf("%w: %w", ErrUnavailable, ErrComputerUseDisabled), "", false},
		{"canceled", context.Canceled, "", false},
		{"deadline", context.DeadlineExceeded, "", false},
		{"unknown", errors.New("unclassified"), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason, retry := displayFallbackReason(tc.err)
			if reason != tc.reason || retry != tc.retry {
				t.Fatalf("got %q/%v, want %q/%v", reason, retry, tc.reason, tc.retry)
			}
		})
	}
}

func TestCopyBGRAOpaque(t *testing.T) {
	src := []byte{0x10, 0x20, 0x30, 0x00, 0xff, 0x00, 0x7f, 0x80, 0xaa}
	dst := make([]byte, 9)
	copyBGRAOpaque(dst, src)
	want := []byte{0x30, 0x20, 0x10, 0xff, 0x7f, 0x00, 0xff, 0xff, 0x00}
	for i := range want {
		if dst[i] != want[i] {
			t.Fatalf("dst=%x want=%x", dst, want)
		}
	}
}
