package computer

import (
	"image"
	"testing"
)

func TestWindowsAbsoluteLandsOnTheSamePixel(t *testing.T) {
	for _, size := range []int{1, 800, 1366, 1920, 2560, 3840, 4480, 7680} {
		for value := range size {
			encoded, ok := windowsAbsolute(value, size)
			if !ok || int(encoded)*size/65536 != value {
				t.Fatalf("pixel %d of %d encodes as %d", value, size, encoded)
			}
		}
		for _, outside := range []int{-1, size} {
			if _, ok := windowsAbsolute(outside, size); ok {
				t.Fatalf("pixel %d of %d was accepted", outside, size)
			}
		}
	}
}

func TestWindowsClickEventsAreOneOrderedList(t *testing.T) {
	desktop := image.Rect(-1920, 0, 2560, 1440)
	events, err := windowsClickEvents(image.Pt(-5, 700), desktop, "left", 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []uint32{mouseMoveExact, 2, 4, 2, 4}
	if len(events) != len(want) {
		t.Fatalf("events = %d", len(events))
	}
	for i, flags := range want {
		if events[i].kind != 0 || events[i].union.flags != flags {
			t.Fatalf("event %d = %+v", i, events[i])
		}
	}
	if events, err = windowsClickEvents(image.Pt(0, 0), desktop, "right", 1); err != nil || events[1].union.flags != 8 || events[2].union.flags != 16 {
		t.Fatalf("right click = %+v, %v", events, err)
	}
	for _, bad := range []struct {
		p      image.Point
		button string
		count  int
	}{{image.Pt(2560, 0), "left", 1}, {image.Pt(0, 0), "middle", 1}, {image.Pt(0, 0), "left", 3}} {
		if _, err := windowsClickEvents(bad.p, desktop, bad.button, bad.count); err == nil {
			t.Fatalf("%+v was accepted", bad)
		}
	}
}
