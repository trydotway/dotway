//go:build linux && !android

package computer

import (
	"errors"
	"testing"
	"time"
)

// Stop and a lost badge both end the renderer. Only the second may bring a
// question of Dotway back.
func TestStopIsNotAFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		end    func(*nativeBadge)
		failed bool
	}{
		"stop": {func(l *nativeBadge) { l.fence() }, false},
		"lost": {func(*nativeBadge) {}, true},
	} {
		l, err := startBadge(t.Context(), newNativeBadge(nil, Window{}, nil, ControlIndicatorRequest{}), ControlStandby,
			func(l *nativeBadge, _ ControlMode, ready chan<- error) error {
				ready <- nil
				tc.end(l)
				return errors.New("renderer ended")
			})
		if err != nil {
			t.Fatal(name, err)
		}
		select {
		case <-l.Stopped():
		case <-time.After(5 * time.Second):
			t.Fatal(name, "still open")
		}
		<-l.done
		if l.Failed() != tc.failed {
			t.Errorf("%s: failed=%v", name, l.Failed())
		}
	}
}
