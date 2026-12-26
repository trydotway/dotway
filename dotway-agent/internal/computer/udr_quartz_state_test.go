package computer

import (
	"image"
	"testing"
	"time"
)

func TestQuartzInputStateClickLandsOnMovedLocation(t *testing.T) {
	var s quartzInputState
	now := time.Unix(100, 0)
	if _, ok := s.button("left", true, now); ok {
		t.Fatal("button without a known location would land on (0,0)")
	}
	p := image.Pt(640, 480)
	if event := s.move(p); event.kind != 5 || event.at != p {
		t.Fatalf("move=%+v", event)
	}
	s.moved(p)
	for want := int64(1); want <= 3; want++ {
		down, ok := s.button("left", true, now)
		if !ok || down.kind != 1 || down.at != p || down.clicks != want {
			t.Fatalf("down %d=%+v ok=%v", want, down, ok)
		}
		s.pressed("left", down, now)
		up, ok := s.button("left", false, now)
		if !ok || up.kind != 2 || up.at != p || up.clicks != want {
			t.Fatalf("up %d=%+v ok=%v", want, up, ok)
		}
		s.released()
		now = now.Add(50 * time.Millisecond)
	}
	if late, _ := s.button("left", true, now.Add(time.Second)); late.clicks != 1 {
		t.Fatalf("late click joined the previous one: %+v", late)
	}
	s.moved(p.Add(image.Pt(4, 0)))
	if moved, _ := s.button("left", true, now); moved.clicks != 1 {
		t.Fatalf("click elsewhere joined the previous one: %+v", moved)
	}
}

func TestQuartzInputStateDragUsesDragEvents(t *testing.T) {
	for name, kind := range map[string]uint32{"left": 6, "right": 7, "middle": 27} {
		var s quartzInputState
		s.moved(image.Pt(10, 10))
		down, _ := s.button(name, true, time.Unix(1, 0))
		s.pressed(name, down, time.Unix(1, 0))
		if event := s.move(image.Pt(20, 20)); event.kind != kind || event.button != quartzButtons[name].id {
			t.Fatalf("%s drag=%+v", name, event)
		}
		s.moved(image.Pt(20, 20))
		if up, _ := s.button(name, false, time.Unix(1, 0)); up.at != image.Pt(20, 20) {
			t.Fatalf("%s released at %v", name, up.at)
		}
		s.released()
		if event := s.move(image.Pt(30, 30)); event.kind != 5 {
			t.Fatalf("%s still dragging after release: %+v", name, event)
		}
	}
}

func TestQuartzInputStateKeysCarryHeldModifiers(t *testing.T) {
	var s quartzInputState
	if got := s.keyFlags("meta", true); got != ModMeta {
		t.Fatalf("meta down=%v", got)
	}
	s.keyed("meta", true)
	s.keyed("shift", true)
	if got := s.keyFlags("z", true); got != ModMeta|ModShift {
		t.Fatalf("chord flags=%v", got)
	}
	s.keyed("z", true)
	s.keyed("z", false)
	s.keyed("shift", false)
	if got := s.keyFlags("meta", false); got != 0 {
		t.Fatalf("meta up=%v", got)
	}
	s.keyed("meta", false)
	if s.modifiers != 0 {
		t.Fatalf("modifiers left behind: %v", s.modifiers)
	}
}
