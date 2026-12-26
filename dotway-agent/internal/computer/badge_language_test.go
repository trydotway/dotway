package computer

import (
	"image"
	"sync/atomic"
	"testing"
	"time"
)

func TestBadgeLanguageOnlyChangesLabel(t *testing.T) {
	var vi atomic.Bool
	for _, dpi := range []int{96, 120, 144, 192} {
		b, err := newBadge(dpi)
		if err != nil {
			t.Fatal(err)
		}
		b.vietnamese = &vi
		for _, title := range []string{"", "Test task"} {
			vi.Store(false)
			base := b.paintTask(ControlStandby, 3*time.Second, 0, title, false, true)
			before := append([]byte(nil), base.Pix...)
			vi.Store(true)
			next := b.paintTask(ControlStandby, 3*time.Second, 0, title, false, true)
			label := image.Rect(goldenScale(13, dpi), goldenScale(46, dpi), goldenScale(154, dpi), goldenScale(80, dpi))
			changed := 0
			for i, v := range before {
				if v != next.Pix[i] {
					changed++
					pt := image.Pt((i%next.Stride)/4, i/next.Stride)
					if !pt.In(label) {
						t.Fatalf("unexpected change at %v, dpi=%d", pt, dpi)
					}
				}
			}
			if changed < 30 {
				t.Fatal("language changed without redrawing status", dpi, title)
			}
		}
	}
}
