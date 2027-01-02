//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"github.com/godbus/dbus/v5"
	"image"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jezek/xgb/shape"
	x "github.com/jezek/xgb/xproto"
)

func (d x11) BeginControl(ctx context.Context, r ControlIndicatorRequest) (ControlLease, error) {
	if waylandSession() {
		return beginWaylandBadge(ctx, r)
	}
	return beginBadge(ctx, d, r, runXBadge)
}

// Current foreground identity and geometry only. Never read window titles,
// capture pixels or retain input permission during the standby interval.
func (x11) badgeForeground(ctx context.Context) (Window, error) {
	a, e := openX(ctx)
	if e != nil {
		return Window{}, e
	}
	defer a.close()
	id, e := a.activeWindowID()
	if e != nil || id <= 1 || id == a.root {
		return Window{}, ErrWindowChanging
	}
	b, e := a.geometry(x.Drawable(id))
	if e != nil {
		return Window{}, e
	}
	pos, e := x.TranslateCoordinates(a.conn, id, a.root, 0, 0).Reply()
	if e != nil {
		return Window{}, e
	}
	w := Window{Bounds: BoundsOf(b.Add(image.Pt(int(pos.DstX), int(pos.DstY)))), WindowID: x11WindowID(id)}
	a.observeX11Owner(id, &w)
	return w, nil
}

type xBadge struct {
	id         x.Window
	gc         x.Gcontext
	g          goldenLayout
	brush      *badgePainter
	at, anchor image.Point
	drag       bool
}

func makeXBadge(a *xClient, m image.Rectangle) (*xBadge, error) {
	c := a.conn
	dpi := 96
	if scale, e := strconv.ParseFloat(os.Getenv("GDK_SCALE"), 64); e == nil && scale >= 1 && scale <= 4 {
		dpi = int(96 * scale)
	}
	g, ok := goldenLayoutFor(m, dpi)
	if !ok {
		return nil, ErrUnavailable
	}
	// Stay below GNOME's panel even when its work area has not yet settled.
	g.chip = g.chip.Add(g.clamp(g.chip.Min.Add(image.Pt(0, goldenScale(18, dpi)))).Sub(g.chip.Min))
	b, e := newBadge(dpi)
	if e != nil {
		return nil, e
	}
	var visual x.Visualid
	for _, screen := range a.setup.Roots {
		if screen.Root != a.root {
			continue
		}
		for _, d := range screen.AllowedDepths {
			if d.Depth != 32 {
				continue
			}
			for _, v := range d.Visuals {
				if v.Class == x.VisualClassTrueColor && v.RedMask == 0xff0000 && v.GreenMask == 0xff00 && v.BlueMask == 255 {
					visual = v.VisualId
					break
				}
			}
		}
	}
	if visual == 0 {
		return nil, errors.New("Dotway badge requires an X11 ARGB visual")
	}
	cmap, e := x.NewColormapId(c)
	if e != nil {
		return nil, e
	}
	if e = x.CreateColormapChecked(c, x.ColormapAllocNone, cmap, a.root, visual).Check(); e != nil {
		return nil, e
	}
	id, e := x.NewWindowId(c)
	if e != nil {
		return nil, e
	}
	gc, e := x.NewGcontextId(c)
	if e != nil {
		return nil, e
	}
	q := g.chip
	events := uint32(x.EventMaskButtonPress | x.EventMaskButtonRelease | x.EventMaskButton1Motion | x.EventMaskExposure | x.EventMaskStructureNotify)
	e = x.CreateWindowChecked(c, 32, id, a.root, int16(q.Min.X), int16(q.Min.Y), uint16(q.Dx()), uint16(q.Dy()), 0, x.WindowClassInputOutput, visual,
		x.CwBackPixel|x.CwBorderPixel|x.CwOverrideRedirect|x.CwEventMask|x.CwColormap, []uint32{0, 0, 1, events, uint32(cmap)}).Check()
	if e != nil {
		return nil, e
	}
	if e = x.CreateGCChecked(c, gc, x.Drawable(id), 0, nil).Check(); e != nil {
		return nil, e
	}
	name := []byte("Dotway Agent")
	x.ChangeProperty(c, x.PropModeReplace, id, x.AtomWmName, x.AtomString, 8, uint32(len(name)), name)
	// No WM focus or input grab. Shape only the compact logo and label.
	if e = x.MapWindowChecked(c, id).Check(); e != nil {
		return nil, e
	}
	return &xBadge{id: id, gc: gc, g: g, brush: b, at: q.Min}, nil
}
func (b *xBadge) paint(a *xClient, mode ControlMode, taskTitle string, start, waiting time.Time, reduced bool) error {
	im := b.brush.paintTask(mode, time.Since(start), badgeElapsed(waiting), taskTitle, false, reduced)
	w, h := im.Rect.Dx(), im.Rect.Dy()
	rows := make([]x.Rectangle, 0, 2*h)
	for y := 0; y < h; y++ {
		for i := 0; i < w; {
			for i < w && im.Pix[y*im.Stride+i*4+3] == 0 {
				i++
			}
			left := i
			for i < w && im.Pix[y*im.Stride+i*4+3] != 0 {
				i++
			}
			if i > left {
				rows = append(rows, x.Rectangle{X: int16(left), Y: int16(y), Width: uint16(i - left), Height: 1})
			}
		}
	}
	if err := shape.RectanglesChecked(a.conn, shape.SoSet, shape.SkBounding, x.ClipOrderingUnsorted, b.id, 0, 0, rows).Check(); err != nil {
		return err
	}
	data := badgeBGRA(im)
	// Respect the X11 maximum request size even at 250% or 400%.
	for row := 0; row < h; {
		n := min(h-row, (192<<10)/(4*w))
		if err := x.PutImageChecked(a.conn, x.ImageFormatZPixmap, x.Drawable(b.id), b.gc, uint16(w), uint16(n), 0, int16(row), 0, 32, data[row*4*w:(row+n)*4*w]).Check(); err != nil {
			return err
		}
		row += n
	}
	return nil
}

// On Mutter a mapped override-redirect window can be invisible in Overview.
// Check the compositor, independently of X11's MapStateViewable.
func gnomeBadgeSettings() (*dbus.Conn, bool, error) {
	reduced := os.Getenv("GTK_ANIMATION_DURATION_SCALE") == "0"
	if !strings.Contains(strings.ToUpper(os.Getenv("XDG_CURRENT_DESKTOP")), "GNOME") {
		return nil, reduced, nil
	}
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		return nil, reduced, ErrUnavailable
	}
	bus, e := dbus.ConnectSessionBus()
	if e != nil {
		return nil, reduced, ErrUnavailable
	}
	if err := badgeCompositorReady(bus); err != nil {
		bus.Close()
		return nil, reduced, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	var val dbus.Variant
	if bus.Object(portalDesktopName, portalDesktopPath).CallWithContext(ctx, "org.freedesktop.portal.Settings.ReadOne", dbus.FlagNoAutoStart, "org.gnome.desktop.interface", "enable-animations").Store(&val) == nil {
		if v, ok := val.Value().(bool); ok && !v {
			reduced = true
		}
	}
	return bus, reduced, nil
}

// highContrast reads the accessibility setting of the desktop. GNOME has none
// for less transparency alone.
func highContrast(ctx context.Context, bus *dbus.Conn) bool {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	read := func(space, key string) any {
		var val dbus.Variant
		if bus.Object(portalDesktopName, portalDesktopPath).CallWithContext(ctx, "org.freedesktop.portal.Settings.ReadOne", dbus.FlagNoAutoStart, space, key).Store(&val) != nil {
			return nil
		}
		return val.Value()
	}
	return read("org.freedesktop.appearance", "contrast") == uint32(1) || read("org.gnome.desktop.a11y.interface", "high-contrast") == true
}
func badgeCompositorReady(bus *dbus.Conn) error {
	if bus == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Millisecond)
	defer cancel()
	var val dbus.Variant
	err := bus.Object("org.gnome.Shell", "/org/gnome/Shell").CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", dbus.FlagNoAutoStart, "org.gnome.Shell", "OverviewActive").Store(&val)
	if err != nil || val.Value() != false {
		return errors.Join(ErrUnavailable, errors.New("leave GNOME Overview to show the Dotway Stop button"))
	}
	return nil
}
func runXBadge(l *nativeBadge, mode ControlMode, ready chan<- error) error {
	bus, reduced, e := gnomeBadgeSettings()
	if e != nil {
		return e
	}
	if bus != nil {
		defer bus.Close()
	}
	solid := bus != nil && highContrast(context.Background(), bus)
	// Dedicated connection, independent of the just-completed request.
	a, e := openX(context.Background())
	if e != nil {
		return e
	}
	defer a.close()
	if e = a.wire.SetDeadline(time.Now().Add(2 * time.Second)); e != nil {
		return e
	}
	if e = shape.Init(a.conn); e != nil {
		return e
	}
	list := make(map[x.Window]*xBadge)
	for _, d := range l.displays {
		b, e := makeXBadge(a, badgeBounds(d.Bounds))
		if e != nil {
			return e
		}
		b.brush.vietnamese = l.vietnamese
		b.brush.setSolid(solid)
		list[b.id] = b
	}
	start := time.Now()
	var waiting time.Time
	taskTitle := l.taskTitle

	paint := func() error {
		for _, b := range list {
			if e := b.paint(a, mode, taskTitle, start, waiting, reduced); e != nil {
				return e
			}
			v, e := x.GetWindowAttributes(a.conn, b.id).Reply()
			if e != nil || v.MapState != x.MapStateViewable {
				return ErrUnavailable
			}
		}
		return nil
	}
	if err := paint(); err != nil {
		return err
	}
	ready <- nil
	ticker := time.NewTicker(12 * time.Millisecond)
	defer ticker.Stop()
	verify := time.NewTicker(300 * time.Millisecond)
	defer verify.Stop()
	for {
		select {
		case <-l.quit:
			return nil
		case u := <-l.changes:
			if err := badgeCompositorReady(bus); err != nil {
				u.ack <- err
				return err
			}
			if u.mode != "" {
				mode = u.mode
				waiting = time.Time{}
				if mode == ControlStandby {
					waiting = time.Now()
				}
			}
			if u.title != nil {
				taskTitle = *u.title
			}
			err := paint()
			u.ack <- err
			if err != nil {
				return err
			}
		case <-verify.C:
			if err := a.wire.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
				return err
			}
			if err := badgeCompositorReady(bus); err != nil {
				return err
			}
			for _, b := range list {
				if err := x.ConfigureWindowChecked(a.conn, b.id, x.ConfigWindowStackMode, []uint32{x.StackModeAbove}).Check(); err != nil {
					return err
				}
			}
		case <-ticker.C:
			repaint := badgeAnimating(start, waiting, reduced)
			for n := 0; n < 96; n++ {
				event, err := a.conn.PollForEvent()
				if err != nil {
					return err
				}
				if event == nil {
					break
				}
				switch v := event.(type) {
				case x.ButtonPressEvent:
					b := list[v.Event]
					if b == nil || v.Detail != 1 {
						continue
					}
					p := image.Pt(int(v.EventX), int(v.EventY))
					if p.In(b.g.stop) {
						l.fence()
						return nil
					}
					b.drag = true
					b.anchor = p
				case x.MotionNotifyEvent:
					b := list[v.Event]
					if b == nil || !b.drag {
						continue
					}
					b.at = b.g.clamp(image.Pt(int(v.RootX), int(v.RootY)).Sub(b.anchor))
					if e := x.ConfigureWindowChecked(a.conn, b.id, x.ConfigWindowX|x.ConfigWindowY, []uint32{uint32(b.at.X), uint32(b.at.Y)}).Check(); e != nil {
						return e
					}
				case x.ButtonReleaseEvent:
					if b := list[v.Event]; b != nil {
						b.drag = false
					}
				case x.ExposeEvent:
					repaint = true
				case x.UnmapNotifyEvent, x.DestroyNotifyEvent:
					return ErrUnavailable
				}
			}
			if repaint {
				if e := paint(); e != nil {
					return e
				}
			}
		}
	}
}
