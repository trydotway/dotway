//go:build linux && !android && cgo && pipewire

package computer

import (
	"encoding/binary"
	"fmt"
	"image"
	"log"
	"time"
)

const (
	// The id of the Dotway App, so that the dock shows the Dotway icon for a
	// question and not a second window without one.
	badgeAppID  = "app.dotway.desktop"
	badgeTopGap = 18 // as on Windows: goldenLayoutFor

	// GNOME zooms a new window in. The transparent canvas is shown first, so
	// that this does not distort the badge's own motion.
	shellMapTime = 200 * time.Millisecond

	wlButtonLeft = 0x110
	noChoice     = -2
	xdgMaximized = 1
)

// badgeWindow puts the pictures of badgePainter on a Wayland desktop.
//
// Wayland gives an application no say in where its window goes and no "always
// on top". The badge therefore asks for an ordinary maximized window that is
// fully transparent and lets every click through, and shows itself in a
// subsurface at the place it has on Windows: top centre, 18 px down. Only the
// visible pixels of the badge take clicks. If the desktop does not maximize
// the window, it shrinks to the badge and the desktop places it.
type badgeWindow struct {
	l   *waylandBadge
	c   *wlConn
	err error

	globals                                              map[string][2]uint32
	registry, compositor, subcompositor, shm, wm, seat   uint32
	viewporter, base, xdg, top, baseView, scaler         uint32
	face, sub, faceView, pointer, touch, sync, frame     uint32
	moving                                               uint32 // frame callback of the last drag step
	cursor, cursorView, enterSerial                      uint32
	pendingSize                                          image.Point
	pendingMaximized, configured, maximized, over, ended bool

	scale     int // in 1/120, as wp_fractional_scale_v1
	canvas    image.Point
	size      image.Point // logical size of the badge surface
	at        image.Point // logical position on the canvas
	moved     bool
	relayout  bool
	dirty     bool
	brush     *badgePainter
	g         goldenLayout
	buffers   []*wlBuffer
	basePixel *wlBuffer

	mode                      ControlMode
	title                     string
	prompt                    *PromptDecision
	started, waiting, retract time.Time
	carded                    time.Time // when a later card came, zero for the first
	aside, hidden, through    bool
	shown                     BadgePrompt // the present card, with the reason why no choice counts
	redraw                    uint32      // frame callback of the empty canvas

	// Where clicks could come from, see watchInput.
	armed      bool        // only a device of this computer can click
	origin     inputOrigin // the last reason against that
	unclean    time.Time   // since when there is one, zero for none
	clean      time.Time   // since when there is none, before armed
	looked     time.Time
	explained  time.Time // when the card began to say why, zero if it does not
	explaining string
	steady     time.Time // when the card changed its size
	refused    bool      // written to the log

	hover, choice  int
	stopState      stopVisual
	dragging       bool
	anchor         image.Point // logical
	pointerAt      image.Point // pixels
	pointerLogical image.Point
	touchID        int
	touching       bool
	touchAt        image.Point
	cursors        map[bool]*badgeCursor // true: the hand over Stop
	hand           bool
}

type badgeCursor struct {
	buffer *wlBuffer
	size   image.Point
	hot    image.Point
}

func openBadgeWindow(l *waylandBadge) (*badgeWindow, error) {
	c, err := dialWayland()
	if err != nil {
		return nil, err
	}
	w := &badgeWindow{
		l: l, c: c, globals: map[string][2]uint32{}, scale: 120, mode: l.mode, title: l.title, prompt: l.prompt,
		hover: noChoice, choice: noChoice,
	}
	if err := w.open(); err != nil {
		w.close()
		return nil, err
	}
	return w, nil
}

func (w *badgeWindow) open() error {
	c := w.c
	w.registry = c.id()
	c.send(1, 1, w.registry) // wl_display.get_registry
	if err := w.roundtrip(); err != nil {
		return err
	}
	bind := func(name string, version uint32) uint32 {
		g, ok := w.globals[name]
		if !ok {
			return 0
		}
		id := c.id()
		c.send(w.registry, 0, g[0], name, min(version, g[1]), id)
		return id
	}
	w.compositor = bind("wl_compositor", 6)
	w.subcompositor = bind("wl_subcompositor", 1)
	w.shm = bind("wl_shm", 1)
	w.wm = bind("xdg_wm_base", 6)
	w.seat = bind("wl_seat", 5)
	w.viewporter = bind("wp_viewporter", 1)
	if w.compositor == 0 || w.subcompositor == 0 || w.shm == 0 || w.wm == 0 || w.seat == 0 || w.viewporter == 0 {
		return fmt.Errorf("%w: this Wayland desktop lacks what the Dotway badge needs", ErrUnavailable)
	}
	surface := func() (surface, view uint32) {
		surface, view = c.id(), c.id()
		c.send(w.compositor, 0, surface)
		c.send(w.viewporter, 1, view, surface)
		return surface, view
	}
	w.base, w.baseView = surface()
	if scales := bind("wp_fractional_scale_manager_v1", 1); scales != 0 {
		w.scaler = c.id()
		c.send(scales, 1, w.scaler, w.base)
	}
	// The canvas itself takes no clicks at all.
	region := c.id()
	c.send(w.compositor, 1, region)
	c.send(w.base, 5, region)
	c.send(region, 0)

	w.xdg, w.top = c.id(), c.id()
	c.send(w.wm, 2, w.xdg, w.base)
	c.send(w.xdg, 1, w.top)
	c.send(w.top, 2, "Dotway Agent")
	c.send(w.top, 3, badgeAppID)
	c.send(w.top, 9) // set_maximized
	c.send(w.base, 6)
	if err := w.until(func() bool { return w.configured }, 2*time.Second); err != nil {
		return err
	}

	w.face, w.faceView = surface()
	w.sub = c.id()
	c.send(w.subcompositor, 1, w.sub, w.face, w.base)
	pixel, err := c.buffer(w.shm, 1, 1)
	if err != nil {
		return err
	}
	w.basePixel = pixel
	if err := w.layout(); err != nil {
		return err
	}
	c.send(w.xdg, 3, 0, 0, w.canvas.X, w.canvas.Y)
	c.send(w.base, 1, pixel.id, 0, 0)
	c.send(w.base, 9, 0, 0, 1, 1)
	c.send(w.baseView, 2, w.canvas.X, w.canvas.Y)
	c.send(w.base, 6)
	if err := w.roundtrip(); err != nil {
		return err
	}
	if w.l.shellMoves {
		// Not an error: the time is over.
		_ = w.until(func() bool { return false }, shellMapTime)
		if w.err != nil || w.ended {
			return w.failure()
		}
	}
	w.freshCard()
	w.dirty = true
	w.paint()
	return w.roundtrip()
}

func (w *badgeWindow) failure() error {
	if w.err != nil {
		return w.err
	}
	return fmt.Errorf("%w: the Dotway badge could not be shown", ErrUnavailable)
}

// roundtrip waits until the compositor has handled everything sent so far.
func (w *badgeWindow) roundtrip() error {
	w.sync = w.c.id()
	w.c.send(1, 0, w.sync)
	return w.until(func() bool { return w.sync == 0 }, 2*time.Second)
}

func (w *badgeWindow) until(met func() bool, limit time.Duration) error {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for !met() {
		if err := w.c.flush(); err != nil {
			w.err = err
		}
		if w.err != nil || w.ended {
			return w.failure()
		}
		select {
		case event, ok := <-w.c.events:
			if !ok {
				w.err = fmt.Errorf("%w: the Wayland compositor ended the connection", ErrUnavailable)
				continue
			}
			w.handle(event)
		case <-timer.C:
			return fmt.Errorf("%w: the Wayland compositor did not answer in time", ErrUnavailable)
		}
	}
	return nil
}

func (w *badgeWindow) loop() {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		w.paint()
		if err := w.c.flush(); err != nil {
			w.err = err
		}
		if w.err != nil || w.ended {
			return
		}
		select {
		case <-w.l.quit:
			return
		case event, ok := <-w.c.events:
			if !ok {
				return
			}
			w.handle(event)
		case update := <-w.l.changes:
			update.ack <- w.update(update)
		case <-tick.C:
			w.settle()
			w.watchInput()
			if w.brush.english() != w.brush.lastEnglish || badgeAnimating(w.started, w.waiting, w.l.reduced) {
				w.dirty = true
			}
		}
	}
}

// close takes the picture away before the window, because GNOME fades a
// closing window out, and returns when the compositor has done both.
func (w *badgeWindow) close() {
	c := w.c
	if w.err == nil && w.top != 0 {
		w.ended = false
		if w.face != 0 {
			c.send(w.face, 1, uint32(0), 0, 0)
			c.send(w.face, 6)
		}
		_ = w.roundtrip()
		w.ended = false
		c.send(w.top, 0)
		c.send(w.xdg, 0)
		if w.sub != 0 {
			c.send(w.sub, 0)
			c.send(w.faceView, 0)
			c.send(w.face, 0)
		}
		c.send(w.baseView, 0)
		if w.scaler != 0 {
			c.send(w.scaler, 0)
		}
		c.send(w.base, 0)
		_ = w.roundtrip()
	}
	for _, b := range w.buffers {
		c.release(b)
	}
	if w.basePixel != nil {
		c.release(w.basePixel)
	}
	for _, cursor := range w.cursors {
		if cursor != nil {
			c.release(cursor.buffer)
		}
	}
	c.close()
}

func (w *badgeWindow) handle(e wlEvent) {
	a := wlArgs{b: e.body}
	switch e.object {
	case 1:
		if e.opcode == 0 { // wl_display.error
			object, code := a.uint(), a.uint()
			w.err = fmt.Errorf("%w: the Wayland compositor refused the badge (object %d, code %d): %s", ErrUnavailable, object, code, a.string())
		}
	case w.registry:
		if e.opcode == 0 {
			name, kind, version := a.uint(), a.string(), a.uint()
			if _, known := w.globals[kind]; !known && !a.bad {
				w.globals[kind] = [2]uint32{name, version}
			}
		}
	case w.sync:
		w.sync = 0
	case w.wm:
		w.c.send(w.wm, 3, a.uint()) // pong
	case w.top:
		switch e.opcode {
		case 0:
			size := image.Pt(a.int(), a.int())
			states := a.array()
			if a.bad {
				return
			}
			w.pendingSize, w.pendingMaximized = size, false
			for ; len(states) >= 4; states = states[4:] {
				if state := binary.NativeEndian.Uint32(states); state == xdgMaximized {
					w.pendingMaximized = size.X > 0 && size.Y > 0
				}
			}
		case 1: // the person closed the window, for example in the Overview
			if w.prompt != nil {
				w.prompt.DeclineLocal()
			}
			w.ended = true
		}
	case w.xdg:
		w.c.send(w.xdg, 4, a.uint())
		if !w.configured || w.pendingMaximized != w.maximized || w.maximized && w.pendingSize != w.canvas {
			w.canvas, w.maximized, w.relayout, w.dirty = w.pendingSize, w.pendingMaximized, true, true
		}
		w.configured = true
	case w.scaler:
		w.rescale(int(a.uint()))
	case w.base:
		if e.opcode == 2 && w.scaler == 0 { // preferred_buffer_scale
			w.rescale(a.int() * 120)
		}
	case w.seat:
		if e.opcode == 0 {
			w.devices(a.uint())
		}
	case w.pointer:
		w.pointerEvent(e.opcode, &a)
	case w.touch:
		w.touchEvent(e.opcode, &a)
	case w.frame:
		w.frame = 0
		if w.started.IsZero() {
			w.started, w.dirty = time.Now(), true
		}
		w.settle()
		if w.animating() {
			w.dirty = true
		}
	case w.moving:
		w.moving = 0
	case w.redraw:
		w.redraw = 0
	default:
		for _, b := range w.buffers {
			if b.id == e.object {
				b.busy = false
			}
		}
	}
}

func (w *badgeWindow) rescale(scale int) {
	if scale >= 90 && scale <= 960 && scale != w.scale {
		w.scale, w.relayout, w.dirty = scale, true, true
		w.dropCursors()
	}
}

func (w *badgeWindow) devices(capabilities uint32) {
	if capabilities&1 != 0 && w.pointer == 0 {
		w.pointer = w.c.id()
		w.c.send(w.seat, 0, w.pointer)
	} else if capabilities&1 == 0 && w.pointer != 0 {
		w.c.send(w.pointer, 1)
		w.pointer = 0
		w.leave()
	}
	if capabilities&4 != 0 && w.touch == 0 {
		w.touch = w.c.id()
		w.c.send(w.seat, 2, w.touch)
	} else if capabilities&4 == 0 && w.touch != 0 {
		w.c.send(w.touch, 0)
		w.touch, w.touching = 0, false
	}
}

func (w *badgeWindow) dpi() int { return (96*w.scale + 60) / 120 }

// pixels converts a whole number of logical pixels.
func (w *badgeWindow) pixels(n int) int { return n * w.scale / 120 }

// snap moves a logical length up to one that is a whole number of screen
// pixels. The compositor then copies the picture instead of blurring it.
func (w *badgeWindow) snap(n int) int {
	for up := range 8 {
		if (n+up)*w.scale%120 == 0 {
			return n + up
		}
	}
	return n
}

func (w *badgeWindow) layout() error {
	dpi := w.dpi()
	if w.brush == nil || w.brush.dpi != dpi {
		brush, err := newBadge(dpi)
		if err != nil {
			return err
		}
		brush.vietnamese = w.l.vietnamese
		brush.setSolid(w.l.solid)
		w.brush = brush
	}
	room := w.canvas
	if !w.maximized {
		room = image.Pt(4096, 4096)
	}
	m := image.Rect(0, 0, w.pixels(room.X), w.pixels(room.Y))
	g, ok := goldenLayoutFor(m, dpi)
	if w.prompt != nil {
		place := func(p BadgePrompt) (goldenLayout, bool) {
			g, ok := goldenPromptLayout(m, dpi, p, w.brush)
			return g, ok && w.brush.promptFits(p, g)
		}
		w.shown, w.explaining = w.prompt.prompt, w.explanation()
		if w.explaining != "" {
			w.shown.note = w.explaining
		}
		if g, ok = place(w.shown); !ok && w.explaining != "" { // no room for the reason
			w.shown = w.prompt.prompt
			g, ok = place(w.shown)
		}
	}
	if !ok {
		return fmt.Errorf("%w: the question does not fit on this display", ErrUnavailable)
	}
	logical := func(px int) int { return (px*120 + w.scale - 1) / w.scale }
	previous := w.size
	w.g, w.size = g, image.Pt(w.snap(logical(g.chip.Dx())), w.snap(logical(g.chip.Dy())))
	switch {
	case !w.maximized:
		w.canvas, w.at = w.size, image.Point{}
	case !w.moved && w.aside:
		// The dialog of GNOME is about 560 wide and in the middle.
		free := (w.canvas.X - 560) / 2
		w.at = w.clamp(image.Pt(w.snap(max(8, (free-w.size.X)/2)), w.snap(badgeTopGap)))
	case !w.moved:
		w.at = image.Pt(w.snap((w.canvas.X-w.size.X)/2), w.snap(badgeTopGap))
	default:
		w.at.X += (previous.X - w.size.X) / 2
		w.at = w.clamp(w.at)
	}
	w.relayout = true
	return nil
}

func (w *badgeWindow) clamp(p image.Point) image.Point {
	down := func(n int) int {
		for w.snap(n) != n && n > 0 {
			n--
		}
		return max(0, n)
	}
	return image.Pt(down(min(p.X, w.canvas.X-w.size.X)), down(min(p.Y, w.canvas.Y-w.size.Y)))
}

func (w *badgeWindow) animating() bool {
	if w.l.reduced {
		return false
	}
	return !w.retract.IsZero() || w.started.IsZero() || badgeAnimating(w.started, w.waiting, false) ||
		w.prompt != nil && time.Since(w.cardSince()) < promptIconAnimTime+40*time.Millisecond
}

// cardSince is the start of the motion of the present card.
func (w *badgeWindow) cardSince() time.Time {
	if !w.carded.IsZero() {
		return w.carded
	}
	return w.started
}

// settle ends the retraction: the answered card is gone, the badge waits.
func (w *badgeWindow) settle() {
	if w.retract.IsZero() || !w.l.reduced && time.Since(w.retract) < promptExpandTime {
		return
	}
	w.retract, w.prompt = time.Time{}, nil
	w.hover, w.choice = noChoice, noChoice
	w.relayout, w.dirty = true, true
}

func (w *badgeWindow) picture(final bool) *image.RGBA {
	age, waiting := badgeElapsed(w.started), badgeElapsed(w.waiting)
	reduced, stopped := w.l.reduced || final, false
	select {
	case <-w.l.stop:
		stopped = true
	default:
	}
	im := w.brush.paintTask(w.mode, age, waiting, w.title, stopped, reduced, w.stopState)
	if w.prompt == nil {
		return im
	}
	age = badgeElapsed(w.cardSince())
	if !w.retract.IsZero() {
		// The same motion backwards.
		age = max(0, promptExpandTime-time.Since(w.retract))
	}
	return w.brush.paintPrompt(im, w.shown, w.g, age, reduced, w.hover)
}

func (w *badgeWindow) free(size image.Point) *wlBuffer {
	kept := w.buffers[:0]
	var free *wlBuffer
	for _, b := range w.buffers {
		if !b.busy && (b.width != size.X || b.height != size.Y) {
			w.c.release(b)
			continue
		}
		kept = append(kept, b)
		if !b.busy && free == nil {
			free = b
		}
	}
	w.buffers = kept
	if free == nil && len(w.buffers) < 6 {
		b, err := w.c.buffer(w.shm, size.X, size.Y)
		if err != nil {
			w.err = err
			return nil
		}
		w.buffers = append(w.buffers, b)
		free = b
	}
	return free
}

// paint shows the current state, at most once per frame of the display.
func (w *badgeWindow) paint() {
	if !w.dirty || w.hidden || w.frame != 0 || w.err != nil {
		return
	}
	relayout := w.relayout
	if relayout {
		if err := w.layout(); err != nil {
			w.err = err
			return
		}
	}
	px := image.Pt(w.pixels(w.size.X), w.pixels(w.size.Y))
	b := w.free(px)
	if b == nil {
		return
	}
	c := w.c
	copyBadge(b.pix, px, w.picture(false))
	if relayout {
		// Size, position and picture change together with the canvas.
		c.send(w.sub, 4) // set_sync
		w.touchable()
	}
	b.busy = true
	c.send(w.face, 1, b.id, 0, 0)
	c.send(w.face, 9, 0, 0, px.X, px.Y)
	c.send(w.faceView, 2, w.size.X, w.size.Y)
	w.frame = c.id()
	c.send(w.face, 3, w.frame)
	c.send(w.face, 6)
	if relayout {
		c.send(w.sub, 1, w.at.X, w.at.Y)
		c.send(w.xdg, 3, 0, 0, w.canvas.X, w.canvas.Y)
		c.send(w.baseView, 2, w.canvas.X, w.canvas.Y)
		c.send(w.base, 6)
		c.send(w.sub, 5) // set_desync
	}
	w.dirty, w.relayout = false, false
}

// touchable gives the badge its clicks: on its visible part, or nowhere.
func (w *badgeWindow) touchable() {
	c := w.c
	region := c.id()
	c.send(w.compositor, 1, region)
	if !w.through {
		for _, r := range badgeRegion(w.picture(true), w.scale) {
			c.send(region, 1, r.Min.X, r.Min.Y, r.Dx(), r.Dy())
		}
	}
	c.send(w.face, 5, region)
	c.send(region, 0)
}

// copyBadge writes the picture into the top left corner of a buffer that can
// be a few transparent pixels larger.
func copyBadge(dst []byte, size image.Point, im *image.RGBA) {
	clear(dst)
	src := badgeBGRA(im)
	row := min(im.Rect.Dx(), size.X) * 4
	for y := range min(im.Rect.Dy(), size.Y) {
		copy(dst[y*size.X*4:][:row], src[y*im.Stride:])
	}
}

// badgeRegion lists the visible part in logical pixels. Clicks beside it reach
// the window below, as through the per-pixel transparency on Windows.
func badgeRegion(im *image.RGBA, scale int) []image.Rectangle {
	var out, open []image.Rectangle // open: spans that go on since an earlier row
	width, height := im.Rect.Dx(), im.Rect.Dy()
	for y := 0; ; y++ {
		var spans []image.Rectangle
		row := (2*y + 1) * scale / 240
		if row < height {
			line := im.Pix[row*im.Stride:][:4*width]
			for x := 0; x < width; x++ {
				if line[4*x+3] == 0 {
					continue
				}
				from := x
				for x < width && line[4*x+3] != 0 {
					x++
				}
				spans = append(spans, image.Rect(from*120/scale, y, (x*120+scale-1)/scale, y+1))
			}
		}
		same := len(spans) == len(open)
		for i := 0; same && i < len(spans); i++ {
			same = spans[i].Min.X == open[i].Min.X && spans[i].Max.X == open[i].Max.X
		}
		if same {
			for i := range open {
				open[i].Max.Y = y + 1
			}
		} else {
			out = append(out, open...)
			open = spans
		}
		if row >= height {
			return append(out, open...)
		}
	}
}

func (w *badgeWindow) update(u waylandBadgeUpdate) error {
	if u.collapse {
		if w.prompt == nil || !w.retract.IsZero() {
			return ErrUnavailable
		}
		if result, ok := w.prompt.Result(); !ok || result.Status != PromptSelected {
			return ErrUnavailable
		}
		// The caller goes on at once; the card retracts meanwhile.
		w.mode, w.title, w.waiting, w.retract = ControlStandby, "", time.Now(), time.Now()
		w.settle()
	}
	if u.card != nil {
		if w.prompt != nil {
			if _, answered := w.prompt.Result(); !answered {
				return ErrUnavailable
			}
		}
		w.prompt, w.carded, w.retract, w.waiting = u.card, time.Now(), time.Time{}, time.Time{}
		w.aside, w.moved = u.aside, false
		w.hover, w.choice = noChoice, noChoice
		w.freshCard()
		if err := w.layout(); err != nil {
			return err
		}
	}
	if u.conceal {
		return w.conceal()
	}
	if u.through != nil {
		if w.prompt != nil && w.retract.IsZero() {
			return ErrUnavailable // a question keeps its clicks
		}
		w.through = *u.through
		w.leave()
		w.touchable()
		w.c.send(w.face, 6)
		return w.roundtrip()
	}
	if u.reveal {
		w.hidden, w.frame, w.relayout = false, 0, true
	}
	if u.mode != "" {
		if u.mode != ControlStandby && u.mode != ControlObserving && u.mode != ControlControlling || w.prompt != nil && w.retract.IsZero() {
			return ErrUnavailable
		}
		w.mode, w.waiting = u.mode, time.Time{}
		if u.mode == ControlStandby {
			w.waiting = time.Now()
		}
	}
	if u.title != nil {
		w.title = *u.title
	}
	w.dirty = true
	return nil
}

// conceal takes the badge off the screen and waits until the compositor has
// drawn the desktop without it.
func (w *badgeWindow) conceal() error {
	w.hidden = true
	w.leave()
	w.c.send(w.face, 1, uint32(0), 0, 0)
	w.c.send(w.face, 6)
	w.redraw = w.c.id()
	w.c.send(w.base, 3, w.redraw)
	w.c.send(w.base, 6)
	if err := w.roundtrip(); err != nil {
		return err
	}
	// Not an error: a canvas below a full screen window is not drawn at all.
	_ = w.until(func() bool { return w.redraw == 0 }, 150*time.Millisecond)
	if w.err != nil || w.ended {
		return w.failure()
	}
	return nil
}

// answerable is false while the card opens or closes, as on Windows.
func (w *badgeWindow) answerable() bool {
	if w.prompt == nil || !w.retract.IsZero() {
		return false
	}
	if _, answered := w.prompt.Result(); answered {
		return false
	}
	if time.Since(w.steady) < badgeSteadyTime {
		return false
	}
	return w.l.reduced || !w.cardSince().IsZero() && time.Since(w.cardSince()) >= promptExpandTime
}

func (w *badgeWindow) choiceAt(pt image.Point) int {
	return goldenPromptChoice(pt, w.g, w.brush.dpi, len(w.prompt.prompt.Options))
}

func (w *badgeWindow) press(pt, logical image.Point, serial uint32) {
	px := func(n int) int { return goldenScale(n, w.brush.dpi) }
	switch {
	case pt.In(w.g.stop):
		w.l.fence()
		w.stopState, w.dirty = stopPressed, true
	case w.prompt != nil && pt.Y >= px(84):
		w.choice = noChoice
		if w.answerable() {
			w.choice = w.choiceAt(pt)
		}
	case w.prompt != nil && pt.Y < px(80) || w.g.contains(pt):
		if !w.maximized {
			w.c.send(w.top, 5, w.seat, serial) // the desktop moves its own window
			return
		}
		w.dragging, w.anchor = true, logical
	}
}

func (w *badgeWindow) motion(pt, logical image.Point) {
	if w.dragging {
		// Positions are relative to the badge, so wait until it has moved.
		if to := w.clamp(w.at.Add(logical.Sub(w.anchor))); w.moving == 0 && to != w.at {
			w.at, w.moved = to, true
			w.moving = w.c.id()
			w.c.send(w.sub, 1, to.X, to.Y)
			w.c.send(w.base, 3, w.moving)
			w.c.send(w.base, 6)
		}
		return
	}
	hover := noChoice
	if w.answerable() {
		hover = w.choiceAt(pt)
	}
	visual := stopNormal
	if pt.In(w.g.stop) {
		visual = stopHover
	}
	if hover != w.hover || visual != w.stopState {
		w.hover, w.stopState, w.dirty = hover, visual, true
	}
	if hand := visual != stopNormal; hand != w.hand {
		w.hand = hand
		w.showCursor()
	}
}

func (w *badgeWindow) release(pt image.Point) {
	if w.choice != noChoice && w.answerable() && w.choice == w.choiceAt(pt) {
		if w.choice == -1 {
			w.prompt.DeclineLocal()
		} else if w.armed && w.checkInput() {
			w.prompt.SelectLocal(w.choice)
		} else {
			w.refuse()
		}
	}
	w.choice, w.dragging = noChoice, false
}

func (w *badgeWindow) leave() {
	if w.hover != noChoice || w.stopState != stopNormal {
		w.hover, w.stopState, w.dirty = noChoice, stopNormal, true
	}
	w.over, w.choice, w.dragging, w.hand = false, noChoice, false, false
}

// position converts the surface position of an event.
func (w *badgeWindow) position(x, y float64) (pixel, logical image.Point) {
	s := float64(w.scale) / 120
	return image.Pt(int(x*s), int(y*s)), image.Pt(int(x), int(y))
}

func (w *badgeWindow) pointerEvent(opcode uint16, a *wlArgs) {
	switch opcode {
	case 0: // enter
		serial, surface := a.uint(), a.uint()
		pt, logical := w.position(a.fixed(), a.fixed())
		if a.bad || surface != w.face {
			return
		}
		w.over, w.enterSerial = true, serial
		w.pointerAt, w.pointerLogical = pt, logical
		w.motion(pt, logical)
		w.showCursor()
	case 1: // leave
		w.leave()
	case 2: // motion
		a.uint()
		pt, logical := w.position(a.fixed(), a.fixed())
		if !a.bad && w.over {
			w.pointerAt, w.pointerLogical = pt, logical
			w.motion(pt, logical)
		}
	case 3: // button
		serial, _, button, state := a.uint(), a.uint(), a.uint(), a.uint()
		if a.bad || !w.over || button != wlButtonLeft {
			return
		}
		if state == 1 {
			w.press(w.pointerAt, w.pointerLogical, serial)
		} else {
			w.release(w.pointerAt)
		}
	}
}

func (w *badgeWindow) touchEvent(opcode uint16, a *wlArgs) {
	switch opcode {
	case 0: // down
		serial, _, surface, id := a.uint(), a.uint(), a.uint(), a.int()
		pt, logical := w.position(a.fixed(), a.fixed())
		if a.bad || w.touching || surface != w.face {
			return
		}
		w.touching, w.touchID, w.touchAt = true, id, pt
		w.motion(pt, logical)
		w.press(pt, logical, serial)
	case 1: // up
		a.uint()
		a.uint()
		if id := a.int(); a.bad || !w.touching || id != w.touchID {
			return
		}
		w.touching = false
		w.release(w.touchAt)
		w.leave()
	case 2: // motion
		a.uint()
		id := a.int()
		pt, logical := w.position(a.fixed(), a.fixed())
		if a.bad || !w.touching || id != w.touchID {
			return
		}
		w.touchAt = pt
		w.motion(pt, logical)
	case 4: // cancel
		w.touching = false
		w.leave()
	}
}

// showCursor draws the user's own pointer: the hand over Stop, else the arrow.
func (w *badgeWindow) showCursor() {
	if !w.over || w.pointer == 0 {
		return
	}
	cursor := w.loadCursor(w.hand)
	if cursor == nil {
		return
	}
	c := w.c
	if w.cursor == 0 {
		w.cursor, w.cursorView = c.id(), c.id()
		c.send(w.compositor, 0, w.cursor)
		c.send(w.viewporter, 1, w.cursorView, w.cursor)
	}
	c.send(w.pointer, 0, w.enterSerial, w.cursor, cursor.hot.X, cursor.hot.Y)
	c.send(w.cursor, 1, cursor.buffer.id, 0, 0)
	c.send(w.cursor, 9, 0, 0, cursor.buffer.width, cursor.buffer.height)
	c.send(w.cursorView, 2, cursor.size.X, cursor.size.Y)
	c.send(w.cursor, 6)
}

func (w *badgeWindow) loadCursor(hand bool) *badgeCursor {
	if cursor, tried := w.cursors[hand]; tried {
		return cursor
	}
	if w.cursors == nil {
		w.cursors = map[bool]*badgeCursor{}
	}
	w.cursors[hand] = nil
	size := w.l.cursorSize
	names := []string{"default", "left_ptr"}
	if hand {
		names = []string{"pointer", "hand2", "hand1"}
	}
	x, err := loadXcursor(xcursorDirs(), w.l.cursors, w.pixels(size), names...)
	if err != nil {
		return nil
	}
	b, err := w.c.buffer(w.shm, x.width, x.height)
	if err != nil {
		return nil
	}
	copy(b.pix, x.pix)
	logical := func(n int) int { return (n*size + x.nominal/2) / x.nominal }
	w.cursors[hand] = &badgeCursor{
		buffer: b, size: image.Pt(max(1, logical(x.width)), max(1, logical(x.height))), hot: image.Pt(logical(x.hotX), logical(x.hotY)),
	}
	return w.cursors[hand]
}

func (w *badgeWindow) dropCursors() {
	for _, cursor := range w.cursors {
		if cursor != nil {
			w.c.release(cursor.buffer)
		}
	}
	w.cursors = nil
}

const (
	badgeSteadyTime  = 400 * time.Millisecond // no choice right after the card changed its size
	badgeQuietTime   = 500 * time.Millisecond // clicks of a session that ended have arrived by then
	badgeExplainTime = 1500 * time.Millisecond
	badgeStuckTime   = 12 * time.Second
)

// asks says that the card waits for a choice of the person.
func (w *badgeWindow) asks() bool {
	if w.prompt == nil || !w.retract.IsZero() || len(w.prompt.prompt.Options) == 0 {
		return false
	}
	_, answered := w.prompt.Result()
	return !answered
}

// freshCard forgets what was open before this card. Nothing could click on it
// then.
func (w *badgeWindow) freshCard() {
	w.armed, w.origin, w.refused = false, inputLocal, false
	w.unclean, w.clean, w.explained, w.steady = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	if w.asks() {
		waylandInputOrigin(w.l.guard)
		if w.origin = waylandInputOrigin(w.l.guard); w.origin == inputLocal {
			w.armed = true
		} else {
			w.unclean = time.Now()
		}
	}
	w.looked = time.Now()
}

// watchInput keeps looking for programs that could click while a question is
// open. A choice counts only if nothing but a device of this computer could have
// made it, from the press to the release. Otherwise the card says why, and the
// person can choose as soon as the reason is gone.
func (w *badgeWindow) watchInput() {
	every := badgeQuietTime / 2
	if w.armed {
		every = time.Second
	}
	if w.asks() && time.Since(w.looked) >= every {
		w.checkInput()
	}
}

func (w *badgeWindow) checkInput() bool {
	w.looked = time.Now()
	if origin := waylandInputOrigin(w.l.guard); origin != inputLocal {
		w.armed, w.origin, w.clean = false, origin, time.Time{}
		w.dropChoice()
		if w.unclean.IsZero() {
			w.unclean = w.looked
		}
		if time.Since(w.unclean) >= badgeExplainTime {
			w.explain()
		}
		return false
	}
	w.unclean = time.Time{}
	if w.armed {
		return true
	}
	if w.clean.IsZero() {
		w.clean = w.looked
	}
	if time.Since(w.clean) < badgeQuietTime || !w.explained.IsZero() && time.Since(w.explained) < badgeExplainTime {
		return false
	}
	// Clicks that a program made before are handled here, while none counts.
	if w.roundtrip() != nil || waylandInputOrigin(w.l.guard) != inputLocal {
		w.clean = time.Time{}
		return false
	}
	w.armed = true
	w.dropChoice()
	if !w.explained.IsZero() {
		w.explained = time.Time{}
		w.invalidatePromptRows()
	}
	return true
}

// dropChoice forgets a press on an option. X stays possible at any time: it
// allows nothing.
func (w *badgeWindow) dropChoice() {
	if w.choice >= 0 {
		w.choice = noChoice
	}
}

// refuse is for a choice that a program could have made.
func (w *badgeWindow) refuse() {
	if !w.refused {
		w.refused = true
		log.Printf("state=badge_choice_not_counted reason=%s", [...]string{"settling", "remote_control_session", "leftover_control_session", "desktop_gives_no_answer"}[w.origin])
	}
	w.explain()
}

func (w *badgeWindow) explain() {
	if w.explained.IsZero() {
		w.explained = time.Now()
	}
	if w.explanation() != w.explaining {
		w.invalidatePromptRows()
	}
}

// A warning can move an option under a stationary pointer. Do not carry
// a highlight or a press from one row layout into another. A fresh motion
// or press will be measured against the new layout.
func (w *badgeWindow) invalidatePromptRows() {
	w.dropChoice() // X is always a refusal, even while the card changes.
	w.hover = noChoice
	w.steady = time.Now()
	w.relayout, w.dirty = true, true
}

// explanation is what the card says while no choice counts.
func (w *badgeWindow) explanation() string {
	if w.explained.IsZero() {
		return ""
	}
	say := func(vi, en string) string {
		if w.brush.english() {
			return en
		}
		return vi
	}
	switch {
	case w.unclean.IsZero():
		return say("Chờ một giây rồi chọn lại.", "Wait a second, then choose again.")
	case w.origin == inputRemote:
		return say("Đang có một phiên điều khiển từ xa, nên lựa chọn ở đây chưa được tính. Hãy dừng phiên đó ở góc trên bên phải rồi chọn.",
			"A remote control session is open, so a program could click here. Stop it at the top right, then choose.")
	case w.origin == inputLeftover && time.Since(w.unclean) < badgeStuckTime:
		return say("Dotway đang dọn một phiên điều khiển mà GNOME để sót. Chờ vài giây rồi chọn.",
			"Dotway clears a control session that GNOME left behind. Wait a few seconds, then choose.")
	case w.origin == inputLeftover:
		return say("GNOME còn giữ một phiên điều khiển bị sót. Đóng các hộp chia sẻ đang mở, hoặc đăng xuất rồi đăng nhập lại, rồi chọn.",
			"GNOME keeps a control session that never ended. Close open sharing dialogs, or sign out and in again, then choose.")
	}
	return say("GNOME chưa cho biết cú bấm đến từ đâu, nên lựa chọn chưa được tính. Thử lại sau vài giây.",
		"GNOME does not say where a click comes from, so no choice counts yet. Try again in a few seconds.")
}
