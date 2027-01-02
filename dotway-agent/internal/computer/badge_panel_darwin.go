package computer

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"math"
	"os"
	"runtime"
	"time"

	"github.com/ebitengine/purego/objc"
)

// The panel process writes one byte for each event: V when the pixels are on
// the screen, S for Stop, D when the person closed the question, and the
// number of the chosen row.
const panelDeclined = 'D'

const (
	panelMouseDown    = 1
	panelMouseUp      = 2
	panelMouseDragged = 6

	eventSourceProcess = 41 // kCGEventSourceUnixProcessID
)

type macBadge struct {
	window, view objc.ID
	g            goldenLayout // in points
	pixels       goldenLayout // the same, in pixels of the renderer
	brush        *badgePainter
	at           image.Point
	hover        int
	pressed      int
	stop         stopVisual
}

// panelState is the same for the badges of all displays.
type panelState struct {
	mode                      ControlMode
	title                     string
	prompt                    *BadgePrompt
	ownQuestion, answered     bool
	reduced                   bool
	mainHeight                int
	started, waiting, retract time.Time
}

func panelSend(o objc.ID, name string, args ...any) objc.ID {
	return objc.Send[objc.ID](o, objc.RegisterName(name), args...)
}
func panelClass(name string) objc.ID { return objc.ID(objc.GetClass(name)) }

// panelPool: a pool belongs to one thread of the system. The goroutine stays on
// it until the pool is drained; on another thread that ends the process.
func panelPool() func() {
	runtime.LockOSThread()
	p := panelSend(panelClass("NSAutoreleasePool"), "new")
	return func() {
		panelSend(p, "drain")
		runtime.UnlockOSThread()
	}
}

// Choices count only after the card has opened completely.
func (s *panelState) open() bool {
	return s.prompt != nil && s.retract.IsZero() && !s.answered && !s.started.IsZero() &&
		(s.reduced || time.Since(s.started) >= promptExpandTime)
}
func (s *panelState) moving() bool {
	return badgeAnimating(s.started, s.waiting, s.reduced) ||
		s.prompt != nil && (!s.retract.IsZero() || !s.reduced && time.Since(s.started) < promptIconAnimTime+40*time.Millisecond)
}
func (s *panelState) frame(at image.Point, size image.Point) cgRect {
	return cgRect{cgPoint{float64(at.X), float64(s.mainHeight - at.Y - size.Y)}, cgSize{float64(size.X), float64(size.Y)}}
}

func (p *macBadge) display(s *panelState) error {
	im := p.brush.paintTask(s.mode, time.Since(s.started), badgeElapsed(s.waiting), s.title, false, s.reduced, p.stop)
	if s.prompt != nil {
		im = p.brush.paintPrompt(im, *s.prompt, p.pixels, promptAge(s.started, s.retract, time.Now()), s.reduced, p.hover)
	}
	var buffer bytes.Buffer
	// Speed over size: the picture only crosses this process.
	if e := (&png.Encoder{CompressionLevel: png.NoCompression}).Encode(&buffer, im); e != nil {
		return e
	}
	data := buffer.Bytes()
	raw := panelSend(panelClass("NSData"), "dataWithBytes:length:", &data[0], uintptr(len(data)))
	picture := panelSend(panelSend(panelClass("NSImage"), "alloc"), "initWithData:", raw)
	if picture == 0 {
		return ErrUnavailable
	}
	panelSend(p.view, "setImage:", picture)
	panelSend(picture, "release")
	panelSend(p.window, "display")
	if !objc.Send[bool](p.window, objc.RegisterName("isVisible")) {
		return ErrUnavailable
	}
	return nil
}

func newMacBadge(s *panelState, monitor image.Rectangle, english bool) (*macBadge, error) {
	brush, e := newBadge(badgePointDPI)
	if e != nil {
		return nil, e
	}
	brush.forceEnglish = english
	brush.setSolid(wantsSolidPanel())
	g, pixels, valid := badgeLayoutInPoints(monitor, s.prompt, brush)
	if !valid {
		return nil, ErrUnavailable
	}
	origin := g.clamp(g.chip.Min.Add(image.Pt(0, 20)))
	rect := s.frame(origin, g.chip.Size())
	w := panelSend(panelSend(panelClass("NSPanel"), "alloc"), "initWithContentRect:styleMask:backing:defer:", rect, uintptr(1<<7), uintptr(2), false)
	if w == 0 {
		return nil, ErrUnavailable
	}
	panelSend(w, "setOpaque:", false)
	panelSend(w, "setBackgroundColor:", panelSend(panelClass("NSColor"), "clearColor"))
	panelSend(w, "setLevel:", int64(25))
	panelSend(w, "setHidesOnDeactivate:", false)
	panelSend(w, "setCollectionBehavior:", uintptr(1|16|256))
	panelSend(w, "setHasShadow:", false)
	panelSend(w, "setSharingType:", uintptr(1))
	rect.Origin = cgPoint{}
	v := panelSend(panelSend(panelClass("NSImageView"), "alloc"), "initWithFrame:", rect)
	if v == 0 {
		return nil, ErrUnavailable
	}
	panelSend(v, "setImageScaling:", uintptr(1))
	panelSend(w, "setContentView:", v)
	panelSend(w, "orderFrontRegardless")
	return &macBadge{window: w, view: v, g: g, pixels: pixels, brush: brush, at: origin, hover: -2, pressed: -2}, nil
}

// compact ends the retraction: the card is gone and the badge keeps its place.
func (p *macBadge) compact(s *panelState) error {
	g, pixels, valid := badgeLayoutInPoints(p.g.monitor, nil, p.brush)
	if !valid {
		return ErrUnavailable
	}
	p.at = g.clamp(image.Pt(p.at.X+(p.g.chip.Dx()-g.chip.Dx())/2, p.at.Y))
	p.g, p.pixels, p.hover, p.pressed = g, pixels, -2, -2
	panelSend(p.window, "setFrame:display:", s.frame(p.at, g.chip.Size()), false)
	return nil
}

func (p *macBadge) choice(s *panelState, local image.Point) int {
	return goldenPromptChoice(local.Mul(badgePixelsPerPoint), p.pixels, badgePointDPI, len(s.prompt.Options))
}

// follow tells whether the pointer changed what the badge shows. The panel
// belongs to a program in the background, which gets no mouse-moved events.
func (p *macBadge) follow(s *panelState, pointer image.Point) bool {
	local := pointer.Sub(p.at)
	inside := local.In(image.Rectangle{Max: p.g.chip.Size()})
	hover, stop := -2, stopNormal
	if inside && local.In(p.g.stop) {
		stop = stopHover
	}
	if inside && s.open() {
		hover = p.choice(s, local)
	}
	changed := hover != p.hover || stop != p.stop
	p.hover, p.stop = hover, stop
	return changed
}

// A question that an AI agent asked is for the person at this Mac: a click
// that another program posted carries the number of that process and does not
// answer it. Dotway's own questions only open System Settings.
func localPanelClick(q *quartzAPI, s *panelState, event objc.ID) bool {
	if s.ownQuestion {
		return true
	}
	source := uintptr(panelSend(event, "CGEvent"))
	return source != 0 && q.getEventInt(source, eventSourceProcess) == 0
}

func panelWrite(b byte) error {
	_, e := os.Stdout.Write([]byte{b})
	return e
}

func panelMain() error {
	q, e := loadQuartz()
	if e != nil {
		return e
	}
	defer panelPool()()
	app := panelSend(panelClass("NSApplication"), "sharedApplication")
	if app == 0 {
		return ErrUnavailable
	}
	panelSend(app, "setActivationPolicy:", 1) // accessory: windows, but no Dock icon
	panelSend(app, "finishLaunching")
	modeName := q.cfString("kCFRunLoopDefaultMode")
	defer q.release(modeName)
	state := &panelState{
		mainHeight: int(q.displayBounds(q.mainDisplay()).Size.Height),
		reduced:    objc.Send[bool](panelSend(panelClass("NSWorkspace"), "sharedWorkspace"), objc.RegisterName("accessibilityDisplayShouldReduceMotion")),
	}
	input := make(chan panelCommand)
	go func() {
		defer close(input)
		dec := json.NewDecoder(os.Stdin)
		for {
			var cmd panelCommand
			if dec.Decode(&cmd) != nil {
				return
			}
			input <- cmd
		}
	}()
	var badges []*macBadge
	var dragged *macBadge
	var anchor image.Point
	ticker := time.NewTicker(12 * time.Millisecond)
	defer ticker.Stop()
	for {
		cmd, ok, update := panelCommand{}, true, false
		select {
		case cmd, ok = <-input:
			update = true
		case <-ticker.C:
		}
		if !ok {
			return nil
		}
		drain := panelPool()
		if update {
			state.mode, state.title = cmd.Mode, cmd.TaskTitle
			for _, b := range badges {
				b.brush.forceEnglish = cmd.English
			}
			if cmd.Mode != ControlStandby && cmd.Mode != ControlObserving && cmd.Mode != ControlControlling {
				return ErrUnavailable
			}
			if len(badges) == 0 {
				if len(cmd.Monitors) == 0 || len(cmd.Monitors) > 64 || cmd.Prompt != nil && cmd.Prompt.Validate() != nil {
					return ErrUnavailable
				}
				state.prompt, state.ownQuestion = cmd.Prompt, cmd.OwnQuestion
				for _, d := range cmd.Monitors {
					b, e := newMacBadge(state, badgeBounds(d.Bounds), cmd.English)
					if e != nil {
						return e
					}
					badges = append(badges, b)
				}
				state.started = time.Now()
			}
			if cmd.Collapse {
				if state.prompt == nil || !state.retract.IsZero() {
					return ErrUnavailable
				}
				state.retract = time.Now()
			}
			state.waiting = time.Time{}
			// A question waits as long as it is open and never fades.
			if cmd.Mode == ControlStandby && (state.prompt == nil || cmd.Collapse) {
				state.waiting = time.Now()
			}
		}
		if state.prompt != nil && !state.retract.IsZero() && (state.reduced || time.Since(state.retract) >= promptExpandTime) {
			state.prompt, state.retract = nil, time.Time{}
			for _, p := range badges {
				if e := p.compact(state); e != nil {
					return e
				}
			}
			for _, p := range badges {
				if e := p.display(state); e != nil {
					return e
				}
			}
		}
		if len(badges) > 0 {
			at := objc.Send[cgPoint](panelClass("NSEvent"), objc.RegisterName("mouseLocation"))
			pointer := image.Pt(int(math.Floor(at.X)), int(math.Floor(float64(state.mainHeight)-at.Y)))
			moving := update || state.moving()
			for _, p := range badges {
				if changed := dragged == nil && p.follow(state, pointer); changed || moving {
					if e := p.display(state); e != nil {
						return e
					}
				}
			}
			if update {
				if e := panelWrite('V'); e != nil {
					return e
				}
			}
		}
		for i := 0; i < 48; i++ {
			ev := panelSend(app, "nextEventMatchingMask:untilDate:inMode:dequeue:", ^uintptr(0), panelSend(panelClass("NSDate"), "distantPast"), objc.ID(modeName), true)
			if ev == 0 {
				break
			}
			kind := int(panelSend(ev, "type"))
			win := panelSend(ev, "window")
			if kind != panelMouseDown && kind != panelMouseUp && kind != panelMouseDragged {
				panelSend(app, "sendEvent:", ev)
				continue
			}
			for _, p := range badges {
				if win != p.window {
					continue
				}
				pt := objc.Send[cgPoint](ev, objc.RegisterName("locationInWindow"))
				local := image.Pt(int(math.Floor(pt.X)), p.g.chip.Dy()-1-int(math.Floor(pt.Y)))
				switch kind {
				case panelMouseDown:
					p.pressed = -2
					switch {
					case local.In(p.g.stop):
						_ = panelWrite('S')
						return nil
					case state.prompt != nil && local.Y >= goldenScale(84, 96):
						if state.open() && localPanelClick(q, state, ev) {
							p.pressed = p.choice(state, local)
						}
					case state.prompt != nil && local.Y < goldenScale(80, 96) || state.prompt == nil && p.g.contains(local):
						dragged = p
						anchor = local
					}
				case panelMouseUp:
					dragged = nil
					if p.pressed != -2 && state.open() && localPanelClick(q, state, ev) && p.pressed == p.choice(state, local) {
						answer := byte(panelDeclined)
						if p.pressed >= 0 {
							answer = '0' + byte(p.pressed)
						}
						state.answered = true
						if e := panelWrite(answer); e != nil {
							return e
						}
					}
					p.pressed = -2
				case panelMouseDragged:
					if dragged == p {
						p.at = p.g.clamp(p.at.Add(local.Sub(anchor)))
						panelSend(p.window, "setFrameOrigin:", state.frame(p.at, p.g.chip.Size()).Origin)
					}
				}
			}
		}
		drain()
	}
}
