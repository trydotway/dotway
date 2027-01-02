//go:build linux && !android && cgo && pipewire

package computer

import (
	"testing"
	"time"
)

func TestBadgeWarningMovesRows(t *testing.T) {
	for _, origin := range []inputOrigin{inputRemote, inputLeftover} {
		w := badgeWindow{hover: 1, choice: 1, origin: origin, unclean: time.Now()}
		w.brush, _ = newBadge(96)
		w.explain()
		if w.hover != noChoice || w.choice != noChoice || w.steady.IsZero() || !w.relayout || !w.dirty {
			t.Fatal("a warning kept the old hover or press")
		}
		// An unchanged explanation must not keep extending the quiet period.
		before := w.steady
		w.explaining = w.explanation()
		w.relayout, w.dirty = false, false
		w.explain()
		if !w.steady.Equal(before) || w.relayout || w.dirty {
			t.Fatal("unchanged warning restarted the layout")
		}
	}
}
