package computer

import (
	"image"
	"time"
)

// Quartz events are self-contained: a mouse event carries its own location,
// dragging uses other event types than moving, a double click is marked on the
// event, and a key event carries the modifier flags. The portable runtime
// sends move, button and key effects one by one, so the adapter remembers what
// the next event needs. The runtime serializes calls per session.
type quartzInputState struct {
	at        image.Point
	known     bool
	held      string
	modifiers Modifier
	clickAt   image.Point
	clickOf   string
	clickTime time.Time
	clicks    int64
}

type quartzMouse struct {
	kind   uint32
	button uint32
	at     image.Point
	clicks int64
}

const quartzMultiClick = 500 * time.Millisecond

var quartzButtons = map[string]struct{ down, up, drag, id uint32 }{
	"left":   {down: 1, up: 2, drag: 6, id: 0},
	"right":  {down: 3, up: 4, drag: 7, id: 1},
	"middle": {down: 25, up: 26, drag: 27, id: 2},
}

func (s *quartzInputState) move(p image.Point) quartzMouse {
	event := quartzMouse{kind: 5, at: p} // kCGEventMouseMoved
	if held, ok := quartzButtons[s.held]; ok {
		event.kind, event.button = held.drag, held.id
	}
	return event
}

func (s *quartzInputState) moved(p image.Point) { s.at, s.known = p, true }

// button plans a press or release at the last moved-to location. It fails
// when no location is known: the event would otherwise land on (0,0).
func (s *quartzInputState) button(name string, down bool, now time.Time) (quartzMouse, bool) {
	codes, ok := quartzButtons[name]
	if !ok || !s.known {
		return quartzMouse{}, false
	}
	event := quartzMouse{kind: codes.up, button: codes.id, at: s.at, clicks: max(s.clicks, 1)}
	if down {
		event.kind, event.clicks = codes.down, 1
		if s.clickOf == name && s.clickAt == s.at && now.Sub(s.clickTime) <= quartzMultiClick {
			event.clicks = min(s.clicks+1, 3)
		}
	}
	return event, true
}

func (s *quartzInputState) pressed(name string, event quartzMouse, now time.Time) {
	s.held, s.clickOf, s.clickAt, s.clickTime, s.clicks = name, name, event.at, now, event.clicks
}

func (s *quartzInputState) released() { s.held = "" }

var quartzModifiers = map[string]Modifier{"ctrl": ModCtrl, "alt": ModAlt, "shift": ModShift, "meta": ModMeta}

// keyFlags returns the modifiers that the event for key must carry.
func (s *quartzInputState) keyFlags(key string, down bool) Modifier {
	mod := quartzModifiers[key]
	if down {
		return s.modifiers | mod
	}
	return s.modifiers &^ mod
}

func (s *quartzInputState) keyed(key string, down bool) { s.modifiers = s.keyFlags(key, down) }
