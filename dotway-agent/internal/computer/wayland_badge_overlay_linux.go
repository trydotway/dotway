//go:build linux && !android && cgo && pipewire

package computer

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"os"
	"slices"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/render"
	"github.com/jezek/xgb/shape"
	"github.com/jezek/xgb/xproto"
)

// The sign of a running call has to stay above the window that the AI works in.
// GNOME gives a Wayland program no way to ask for that, and puts every new
// window of a program in front with the keyboard. It does give it to X11
// programs: an override-redirect window lies above all others, also above a
// full screen one, and never gets the keyboard. GNOME starts Xwayland for them
// in every Wayland session by itself.
//
// So this sign is drawn through Xwayland, with the same pictures. It shows that
// the AI works and takes Stop, and nothing else: any X11 program can click there
// or draw over it. Questions and permission requests stay in the Wayland window,
// where a choice counts only if a device of this computer made it. The consent
// for pictures and input is given in the dialogs of GNOME as before, and
// GNOME's own orange sign stays in the top bar.
type badgeOverlay struct {
	l     *waylandBadge
	a     *xClient
	atoms overlayAtoms
	sync  byte          // major opcode of the SYNC extension
	press xproto.Cursor // the pointer over Stop

	signs   []*overlaySign // one on each display
	events  chan xgb.Event
	listens bool
	areas   []overlayArea
	told    []byte // what GNOME said about them
	checked time.Time

	mode             ControlMode
	title            string
	started, waiting time.Time
	hidden, through  bool
	stopState        stopVisual
	dirty            bool
	gone             error
}

type overlayAtoms struct {
	counter, drawn, workareas, windowType, notification xproto.Atom
}

// overlayArea is the free part of one display in the places of X11.
type overlayArea struct {
	at  image.Rectangle
	dpi int
}

type overlaySign struct {
	id      xproto.Window
	colours xproto.Colormap
	gc      xproto.Gcontext
	pixels  xproto.Pixmap // drawn here first, then copied in one step
	counter uint32
	value   int64
	drawn   int64 // the last value that GNOME has shown
	area    overlayArea
	g       goldenLayout
	brush   *badgePainter
	at      image.Point
	drag    bool
	anchor  image.Point
}

const (
	overlayRefresh = 500 * time.Millisecond
	overlayPatient = 400 * time.Millisecond // a frame of a slow desktop
	overlayOpening = 2 * time.Second        // the first one, with a new window
)

var errOverlayEnded = fmt.Errorf("%w: Xwayland ended", ErrUnavailable)

// overlayPossible says whether this desktop lets the sign stay on top. Tests
// turn it off.
var overlayPossible = func() bool { return os.Getenv("DISPLAY") != "" }

func openBadgeOverlay(l *waylandBadge) (*badgeOverlay, error) {
	if !overlayPossible() {
		return nil, fmt.Errorf("%w: this desktop runs no Xwayland", ErrUnavailable)
	}
	a, err := dialX(context.Background())
	if err != nil {
		return nil, err
	}
	o := &badgeOverlay{l: l, a: a, mode: l.mode, title: l.title, events: make(chan xgb.Event, 256), started: time.Now()}
	if err := o.open(); err != nil {
		o.close()
		return nil, err
	}
	return o, nil
}

func (o *badgeOverlay) open() error {
	o.alive()
	c := o.a.conn
	if err := errors.Join(shape.Init(c), render.Init(c)); err != nil {
		return err
	}
	extension, err := xproto.QueryExtension(c, 4, "SYNC").Reply()
	if err != nil || !extension.Present {
		return fmt.Errorf("%w: Xwayland has no SYNC extension", ErrUnavailable)
	}
	o.sync = extension.MajorOpcode
	if err := o.initialiseSync(); err != nil {
		return err
	}
	for name, atom := range map[string]*xproto.Atom{
		"_NET_WM_SYNC_REQUEST_COUNTER": &o.atoms.counter, "_NET_WM_FRAME_DRAWN": &o.atoms.drawn, "_GTK_WORKAREAS_D0": &o.atoms.workareas,
		"_NET_WM_WINDOW_TYPE": &o.atoms.windowType, "_NET_WM_WINDOW_TYPE_NOTIFICATION": &o.atoms.notification,
	} {
		if *atom, err = o.a.atom(name, false); err != nil {
			return err
		}
	}
	o.press = o.hand()
	if o.areas, err = o.displays(); err != nil {
		return err
	}
	o.listens = true
	go o.listen()
	for _, area := range o.areas {
		s, err := o.sign(area)
		if err != nil {
			return err
		}
		o.signs = append(o.signs, s)
	}
	if err := o.paint(); err != nil {
		return err
	}
	for _, s := range o.signs {
		if err := xproto.MapWindowChecked(c, s.id).Check(); err != nil {
			return err
		}
	}
	// The call may start only when the person can see the sign. GNOME hides every
	// window while its Overview is open. The sign is then there as soon as that
	// closes, and GNOME's own orange sign is in the top bar all the time. An
	// ordinary window would come up in front of the programs afterwards.
	limit := overlayOpening
	if overviewOpen(o.l.bus) {
		limit = overlayPatient
	}
	drawn, err := o.shown(2, limit)
	if err != nil {
		return err
	}
	if !drawn && !overviewOpen(o.l.bus) {
		return fmt.Errorf("%w: GNOME did not show the Dotway sign", ErrUnavailable)
	}
	o.started, o.dirty = time.Now(), true
	return nil
}

func overviewOpen(bus *dbus.Conn) bool {
	if bus == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	var open bool
	err := bus.Object("org.gnome.Shell", "/org/gnome/Shell").
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", dbus.FlagNoAutoStart, "org.gnome.Shell", "OverviewActive").Store(&open)
	return err == nil && open
}

// alive gives the connection some more seconds. A desktop that hangs ends it.
func (o *badgeOverlay) alive() { _ = o.a.wire.SetDeadline(time.Now().Add(6 * time.Second)) }

func (o *badgeOverlay) listen() {
	defer close(o.events)
	for {
		event, err := o.a.conn.WaitForEvent()
		if event == nil && err == nil {
			return
		}
		if event != nil {
			o.events <- event
		}
	}
}

func (o *badgeOverlay) close() {
	for _, s := range o.signs {
		xproto.DestroyWindow(o.a.conn, s.id)
	}
	_, _ = xproto.GetInputFocus(o.a.conn).Reply() // everything before has arrived
	if !o.listens {
		o.a.close()
		return
	}
	o.a.stop()
	o.a.conn.Close()
	for range o.events {
	}
	_ = o.a.wire.Close()
}

// displays asks GNOME where its displays are and how large it draws there.
func (o *badgeOverlay) displays() ([]overlayArea, error) {
	reply, err := xproto.GetProperty(o.a.conn, false, o.a.root, o.atoms.workareas, xproto.AtomCardinal, 0, 256).Reply()
	if err != nil {
		return nil, err
	}
	if len(o.areas) > 0 && bytes.Equal(reply.Value, o.told) {
		return o.areas, nil // another scale changes the top bar, and so the area
	}
	o.told = reply.Value
	var areas []overlayArea
	for b := reply.Value; len(b) >= 16; b = b[16:] {
		x, y := int(xgb.Get32(b)), int(xgb.Get32(b[4:]))
		areas = append(areas, overlayArea{at: image.Rect(x, y, x+int(xgb.Get32(b[8:])), y+int(xgb.Get32(b[12:]))), dpi: 96})
	}
	if len(areas) == 0 || len(areas) > 16 {
		return nil, fmt.Errorf("%w: GNOME does not say where its displays are", ErrUnavailable)
	}
	scales := displayScales(o.l.bus)
	for i := range areas {
		middle := areas[i].at.Min.Add(areas[i].at.Size().Div(2))
		for _, d := range scales {
			if middle.In(d.at) {
				areas[i].dpi = d.dpi
			}
		}
	}
	return areas, nil
}

// displayScales returns the displays with the size that X11 programs draw in.
// GNOME enlarges X11 windows itself when it counts in logical pixels.
func displayScales(bus *dbus.Conn) []overlayArea {
	if bus == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	type spec struct{ Connector, Vendor, Product, Serial string }
	var serial uint32
	var monitors []struct {
		Spec  spec
		Modes []struct {
			ID            string
			Width, Height int32
			Refresh, Best float64
			Scales        []float64
			Properties    map[string]dbus.Variant
		}
		Properties map[string]dbus.Variant
	}
	var logical []struct {
		X, Y       int32
		Scale      float64
		Transform  uint32
		Primary    bool
		Monitors   []spec
		Properties map[string]dbus.Variant
	}
	var properties map[string]dbus.Variant
	const name = "org.gnome.Mutter.DisplayConfig"
	if err := bus.Object(name, "/org/gnome/Mutter/DisplayConfig").
		CallWithContext(ctx, name+".GetCurrentState", dbus.FlagNoAutoStart).Store(&serial, &monitors, &logical, &properties); err != nil {
		return nil
	}
	mode, _ := properties["layout-mode"].Value().(uint32)
	var out []overlayArea
	for _, l := range logical {
		if mode != 2 || l.Scale <= 0 { // 2: X11 programs see every pixel
			continue
		}
		for _, m := range monitors {
			if len(l.Monitors) == 0 || m.Spec != l.Monitors[0] {
				continue
			}
			for _, each := range m.Modes {
				if current, _ := each.Properties["is-current"].Value().(bool); current {
					w, h := int(each.Width), int(each.Height)
					if l.Transform%2 == 1 {
						w, h = h, w
					}
					out = append(out, overlayArea{at: image.Rect(int(l.X), int(l.Y), int(l.X)+w, int(l.Y)+h), dpi: int(96*l.Scale + .5)})
				}
			}
		}
	}
	return out
}

func (o *badgeOverlay) sign(area overlayArea) (*overlaySign, error) {
	c := o.a.conn
	g, ok := goldenLayoutFor(area.at, area.dpi)
	if !ok {
		return nil, fmt.Errorf("%w: the display is too small for the Dotway sign", ErrUnavailable)
	}
	brush, err := newBadge(area.dpi)
	if err != nil {
		return nil, err
	}
	brush.vietnamese = o.l.vietnamese
	brush.setSolid(o.l.solid)
	var visual xproto.Visualid
	for _, screen := range o.a.setup.Roots {
		for _, d := range screen.AllowedDepths {
			for _, v := range d.Visuals {
				if screen.Root == o.a.root && d.Depth == 32 && v.Class == xproto.VisualClassTrueColor && v.RedMask == 0xff0000 && v.GreenMask == 0xff00 && v.BlueMask == 0xff {
					visual = v.VisualId
				}
			}
		}
	}
	if visual == 0 {
		return nil, fmt.Errorf("%w: Xwayland has no transparent windows", ErrUnavailable)
	}
	s := &overlaySign{area: area, g: g, brush: brush, at: g.chip.Min}
	var ids [5]uint32
	for i := range ids {
		if ids[i], err = c.NewId(); err != nil {
			return nil, err
		}
	}
	s.colours, s.id, s.gc, s.pixels, s.counter = xproto.Colormap(ids[0]), xproto.Window(ids[1]), xproto.Gcontext(ids[2]), xproto.Pixmap(ids[3]), ids[4]
	if err := xproto.CreateColormapChecked(c, xproto.ColormapAllocNone, s.colours, o.a.root, visual).Check(); err != nil {
		return nil, err
	}
	w, h := uint16(g.chip.Dx()), uint16(g.chip.Dy())
	events := uint32(xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease | xproto.EventMaskPointerMotion | xproto.EventMaskLeaveWindow |
		xproto.EventMaskExposure | xproto.EventMaskStructureNotify)
	if err := xproto.CreateWindowChecked(c, 32, s.id, o.a.root, int16(s.at.X), int16(s.at.Y), w, h, 0, xproto.WindowClassInputOutput, visual,
		xproto.CwBackPixel|xproto.CwBorderPixel|xproto.CwOverrideRedirect|xproto.CwEventMask|xproto.CwColormap,
		[]uint32{0, 0, 1, events, uint32(s.colours)}).Check(); err != nil {
		return nil, err
	}
	if err := errors.Join(
		xproto.CreatePixmapChecked(c, 32, s.pixels, xproto.Drawable(s.id), w, h).Check(),
		xproto.CreateGCChecked(c, s.gc, xproto.Drawable(s.id), 0, nil).Check(),
		o.createCounter(s.counter),
	); err != nil {
		return nil, err
	}
	name := []byte("Dotway Agent")
	xproto.ChangeProperty(c, xproto.PropModeReplace, s.id, xproto.AtomWmName, xproto.AtomString, 8, uint32(len(name)), name)
	class := []byte(badgeAppID + "\x00" + badgeAppID + "\x00")
	xproto.ChangeProperty(c, xproto.PropModeReplace, s.id, xproto.AtomWmClass, xproto.AtomString, 8, uint32(len(class)), class)
	kind, counters := make([]byte, 4), make([]byte, 8)
	xgb.Put32(kind, uint32(o.atoms.notification))
	xproto.ChangeProperty(c, xproto.PropModeReplace, s.id, o.atoms.windowType, xproto.AtomAtom, 32, 1, kind)
	// Two counters: GNOME answers each even value of the second one as soon as
	// it has drawn the window.
	xgb.Put32(counters, s.counter)
	xgb.Put32(counters[4:], s.counter)
	xproto.ChangeProperty(c, xproto.PropModeReplace, s.id, o.atoms.counter, xproto.AtomCardinal, 32, 2, counters)
	return s, o.touchable(s)
}

func (o *badgeOverlay) drop(s *overlaySign) {
	c := o.a.conn
	xproto.DestroyWindow(c, s.id)
	xproto.FreePixmap(c, s.pixels)
	xproto.FreeGC(c, s.gc)
	xproto.FreeColormap(c, s.colours)
	c.NewRequest(o.syncRequest(6, s.counter), c.NewCookie(false, false))
}

// touchable gives the sign its clicks: on its visible part, or nowhere.
func (o *badgeOverlay) touchable(s *overlaySign) error {
	var rows []xproto.Rectangle
	if !o.through && !o.hidden {
		im := s.brush.paintTask(o.mode, time.Hour, 0, "", false, true)
		for _, r := range badgeRegion(im, 120) {
			rows = append(rows, xproto.Rectangle{X: int16(r.Min.X), Y: int16(r.Min.Y), Width: uint16(r.Dx()), Height: uint16(r.Dy())})
		}
	}
	return shape.RectanglesChecked(o.a.conn, shape.SoSet, shape.SkInput, xproto.ClipOrderingUnsorted, s.id, 0, 0, rows).Check()
}

func (o *badgeOverlay) paint() error {
	o.dirty = false
	stopped := false
	select {
	case <-o.l.stop:
		stopped = true
	default:
	}
	for _, s := range o.signs {
		size := s.g.chip.Size()
		data := make([]byte, 4*size.X*size.Y)
		if !o.hidden {
			copyBadge(data, size, s.brush.paintTask(o.mode, badgeElapsed(o.started), badgeElapsed(o.waiting), o.title, stopped, o.l.reduced, o.stopState))
		}
		// A request has at most 256 KiB, also at 400 %.
		for row := 0; row < size.Y; {
			n := min(size.Y-row, (192<<10)/(4*size.X))
			if err := xproto.PutImageChecked(o.a.conn, xproto.ImageFormatZPixmap, xproto.Drawable(s.pixels), s.gc, uint16(size.X), uint16(n), 0, int16(row), 0, 32,
				data[4*size.X*row:4*size.X*(row+n)]).Check(); err != nil {
				return err
			}
			row += n
		}
		if err := xproto.CopyAreaChecked(o.a.conn, xproto.Drawable(s.pixels), xproto.Drawable(s.id), s.gc, 0, 0, 0, 0, uint16(size.X), uint16(size.Y)).Check(); err != nil {
			return err
		}
	}
	return nil
}

// shown waits until GNOME has drawn the signs again so many times. X11 and
// Wayland reach it on two ways: the first frame can still miss a picture that
// was painted just before, the second cannot. GNOME draws nothing of a sign that
// is not on the screen, for example in the Overview; drawn is false then.
func (o *badgeOverlay) shown(frames int, limit time.Duration) (drawn bool, err error) {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for range frames {
		for _, s := range o.signs {
			s.value += 2
			o.setCounter(s.counter, s.value)
		}
		for !o.allDrawn() {
			select {
			case event, ok := <-o.events:
				if !ok {
					return false, errOverlayEnded
				}
				o.handle(event)
			case <-timer.C:
				return false, nil
			}
		}
	}
	return true, nil
}

// settle makes a new shape count for the pointer. Mutter 46 takes it over with
// the next frame, but remembers which window the pointer is on, and in which area
// around it that stays so, until some window moves. Without this a click of the AI
// could still land on the sign, and later one of the person on Stop miss it.
func (o *badgeOverlay) settle() error {
	if _, err := o.shown(1, overlayPatient); err != nil {
		return err
	}
	for _, s := range o.signs {
		for _, x := range []int{s.at.X + 1, s.at.X} { // both before the next frame
			xproto.ConfigureWindow(o.a.conn, s.id, xproto.ConfigWindowX, []uint32{uint32(int32(x))})
		}
	}
	_, err := o.shown(1, overlayPatient)
	return err
}

func (o *badgeOverlay) allDrawn() bool {
	for _, s := range o.signs {
		if s.drawn < s.value {
			return false
		}
	}
	return true
}

// loop runs until the call ends. It returns an error when the sign is gone
// without that.
func (o *badgeOverlay) loop() error {
	tick := time.NewTicker(16 * time.Millisecond)
	defer tick.Stop()
	for {
		if o.dirty {
			if err := o.paint(); err != nil {
				return err
			}
		}
		if o.gone != nil {
			return o.gone
		}
		select {
		case <-o.l.quit:
			return nil
		case event, ok := <-o.events:
			if !ok {
				return errOverlayEnded
			}
			o.handle(event)
		case update := <-o.l.changes:
			err := o.update(update)
			update.ack <- err
		case <-tick.C:
			if len(o.signs) > 0 && o.signs[0].brush.english() != o.signs[0].brush.lastEnglish || badgeAnimating(o.started, o.waiting, o.l.reduced) {
				o.dirty = true
			}
			if time.Since(o.checked) >= overlayRefresh {
				if err := o.refresh(); err != nil {
					return err
				}
			}
		}
	}
}

// refresh keeps the signs on the displays that are there, and in front of
// everything that another program put above them.
func (o *badgeOverlay) refresh() error {
	o.checked = time.Now()
	o.alive()
	areas, err := o.displays()
	if err != nil {
		return err
	}
	if !slices.Equal(areas, o.areas) {
		former := o.signs
		o.areas, o.signs = areas, nil
		for _, area := range areas {
			s, err := o.sign(area)
			if err != nil {
				return err
			}
			o.signs = append(o.signs, s)
		}
		if err := o.paint(); err != nil {
			return err
		}
		for _, s := range o.signs {
			xproto.MapWindow(o.a.conn, s.id)
		}
		for _, s := range former {
			o.drop(s)
		}
	}
	for _, s := range o.signs {
		attributes, err := xproto.GetWindowAttributes(o.a.conn, s.id).Reply()
		if err != nil {
			return err
		}
		if attributes.MapState == xproto.MapStateUnmapped {
			xproto.MapWindow(o.a.conn, s.id)
			o.dirty = true
		}
		// Nothing happens if it is in front already.
		if err := xproto.ConfigureWindowChecked(o.a.conn, s.id, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove}).Check(); err != nil {
			return err
		}
	}
	return nil
}

func (o *badgeOverlay) update(u waylandBadgeUpdate) error {
	switch {
	case u.collapse, u.card != nil:
		return ErrUnavailable // questions have a window of their own
	case u.conceal:
		o.hidden = true
		if err := o.paint(); err != nil {
			return err
		}
		_, err := o.shown(2, overlayPatient)
		return err
	case u.through != nil:
		o.through = *u.through
		for _, s := range o.signs {
			s.drag = false
			if err := o.touchable(s); err != nil {
				return err
			}
		}
		return o.settle()
	case u.reveal:
		o.hidden = false
	}
	if u.mode != "" {
		o.mode, o.waiting = u.mode, time.Time{}
		if u.mode == ControlStandby {
			o.waiting = time.Now()
		}
	}
	if u.title != nil {
		o.title = *u.title
	}
	o.dirty = true
	return nil
}

func (o *badgeOverlay) of(id xproto.Window) *overlaySign {
	for _, s := range o.signs {
		if s.id == id {
			return s
		}
	}
	return nil
}

func (o *badgeOverlay) handle(event xgb.Event) {
	switch e := event.(type) {
	case xproto.ClientMessageEvent:
		if s := o.of(e.Window); s != nil && e.Type == o.atoms.drawn && len(e.Data.Data32) >= 2 {
			s.drawn = max(s.drawn, int64(e.Data.Data32[1])<<32|int64(e.Data.Data32[0]))
		}
	case xproto.ButtonPressEvent:
		s := o.of(e.Event)
		if s == nil || e.Detail != 1 {
			return
		}
		p := image.Pt(int(e.EventX), int(e.EventY))
		if p.In(s.g.stop) {
			o.l.fence()
			o.visual(stopPressed)
			return
		}
		s.drag, s.anchor = s.g.contains(p), p
	case xproto.ButtonReleaseEvent:
		if s := o.of(e.Event); s != nil {
			s.drag = false
		}
	case xproto.MotionNotifyEvent:
		s := o.of(e.Event)
		if s == nil {
			return
		}
		if s.drag {
			if to := s.g.clamp(image.Pt(int(e.RootX), int(e.RootY)).Sub(s.anchor)); to != s.at {
				s.at = to
				xproto.ConfigureWindow(o.a.conn, s.id, xproto.ConfigWindowX|xproto.ConfigWindowY, []uint32{uint32(int32(to.X)), uint32(int32(to.Y))})
			}
			return
		}
		if image.Pt(int(e.EventX), int(e.EventY)).In(s.g.stop) {
			o.visual(stopHover)
		} else {
			o.visual(stopNormal)
		}
	case xproto.LeaveNotifyEvent:
		if s := o.of(e.Event); s != nil && !s.drag {
			o.visual(stopNormal)
		}
	case xproto.ExposeEvent:
		o.dirty = true
	case xproto.DestroyNotifyEvent:
		if o.of(e.Window) != nil {
			o.gone = fmt.Errorf("%w: another program closed the Dotway sign", ErrUnavailable)
		}
	}
}

func (o *badgeOverlay) visual(v stopVisual) {
	if v == o.stopState || o.stopState == stopPressed {
		return
	}
	o.stopState, o.dirty = v, true
	cursor := xproto.Cursor(0) // the one of the desktop
	if v != stopNormal {
		cursor = o.press
	}
	for _, s := range o.signs {
		xproto.ChangeWindowAttributes(o.a.conn, s.id, xproto.CwCursor, []uint32{uint32(cursor)})
	}
}

// hand loads the pointer that the person's theme shows over a button. Zero
// leaves the arrow.
func (o *badgeOverlay) hand() xproto.Cursor {
	c := o.a.conn
	picture, err := loadXcursor(xcursorDirs(), o.l.cursors, o.l.cursorSize, "pointer", "hand2", "hand1")
	if err != nil {
		return 0
	}
	formats, err := render.QueryPictFormats(c).Reply()
	if err != nil {
		return 0
	}
	var format render.Pictformat
	for _, f := range formats.Formats {
		if f.Depth == 32 && f.Type == render.PictTypeDirect && f.Direct.AlphaMask == 0xff && f.Direct.AlphaShift == 24 && f.Direct.RedShift == 16 && f.Direct.BlueShift == 0 {
			format = f.Id
		}
	}
	var ids [4]uint32
	for i := range ids {
		if ids[i], err = c.NewId(); err != nil {
			return 0
		}
	}
	pixels, gc, source, cursor := xproto.Pixmap(ids[0]), xproto.Gcontext(ids[1]), render.Picture(ids[2]), xproto.Cursor(ids[3])
	w, h := uint16(picture.width), uint16(picture.height)
	if format == 0 || xproto.CreatePixmapChecked(c, 32, pixels, xproto.Drawable(o.a.root), w, h).Check() != nil {
		return 0
	}
	defer xproto.FreePixmap(c, pixels)
	if errors.Join(
		xproto.CreateGCChecked(c, gc, xproto.Drawable(pixels), 0, nil).Check(),
		xproto.PutImageChecked(c, xproto.ImageFormatZPixmap, xproto.Drawable(pixels), gc, w, h, 0, 0, 0, 32, picture.pix).Check(),
		render.CreatePictureChecked(c, source, xproto.Drawable(pixels), format, 0, nil).Check(),
		render.CreateCursorChecked(c, cursor, source, uint16(picture.hotX), uint16(picture.hotY)).Check(),
	) != nil {
		return 0
	}
	render.FreePicture(c, source)
	xproto.FreeGC(c, gc)
	return cursor
}

// The SYNC extension, of which xgb has no copy.

func (o *badgeOverlay) syncRequest(minor byte, words ...uint32) []byte {
	b := binary.NativeEndian.AppendUint16([]byte{o.sync, minor}, uint16(1+len(words)))
	for _, w := range words {
		b = binary.NativeEndian.AppendUint32(b, w)
	}
	return b
}

func (o *badgeOverlay) initialiseSync() error {
	cookie := o.a.conn.NewCookie(true, true)
	o.a.conn.NewRequest(o.syncRequest(0, uint32(binary.NativeEndian.Uint16([]byte{3, 1}))), cookie)
	_, err := cookie.Reply()
	return err
}

func (o *badgeOverlay) createCounter(id uint32) error {
	cookie := o.a.conn.NewCookie(true, false)
	o.a.conn.NewRequest(o.syncRequest(2, id, 0, 0), cookie)
	return cookie.Check()
}

func (o *badgeOverlay) setCounter(id uint32, value int64) {
	o.a.conn.NewRequest(o.syncRequest(3, id, uint32(value>>32), uint32(value)), o.a.conn.NewCookie(false, false))
}
