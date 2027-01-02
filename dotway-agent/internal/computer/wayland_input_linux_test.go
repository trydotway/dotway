//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

// inputPortal plays the RemoteDesktop portal of xdg-desktop-portal 1.18 with
// GNOME 46, the person in its dialog and one program with a text field.
type inputPortal struct {
	t      *testing.T
	portal *w12PortalFixture // sessions, tokens and answers
	conn   *dbus.Conn

	mu        sync.Mutex
	asked     uint32
	persist   uint32
	refuse    bool // Allow Remote Interaction stays off
	noDisplay bool
	clipboard bool // Allow Clipboard Access
	wanted    bool
	events    []string
	held      map[string]int
	pasted    string
	takes     bool // the program reads the clipboard
	kinds     []string
	content   string
	offered   bool
	own       bool // Dotway has put its text there
	ownRead   int  // and tried to read it: the real backend ends then
	serial    uint32
	waiting   map[uint32]*os.File
	session   dbus.ObjectPath
	onNotify  func(string)
}

func newInputPortal(t *testing.T) *inputPortal {
	client, portal := w12ScreenCastFixture(t)
	portal.setTick(true)
	p := &inputPortal{t: t, portal: portal, conn: portal.conn, clipboard: true, takes: true, held: map[string]int{}, waiting: map[uint32]*os.File{}}
	for iface, value := range map[string]any{portalRemoteDesktopIface: (*remotePart)(p), portalClipboard: (*clipboardPart)(p)} {
		if err := portal.conn.Export(value, portalDesktopPath, iface); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := prop.Export(portal.conn, portalDesktopPath, prop.Map{
		portalScreenCastIface:    {"version": {Value: uint32(5), Emit: prop.EmitConst}},
		portalRemoteDesktopIface: {"version": {Value: uint32(2), Emit: prop.EmitConst}},
		portalClipboard:          {"version": {Value: uint32(1), Emit: prop.EmitConst}},
	}); err != nil {
		t.Fatal(err)
	}
	_ = client
	setLayout(t, waylandLayout{name: "us", latin: true, ascii: true})
	return p
}

func setLayout(t *testing.T, l waylandLayout) {
	before := keyboardLayout
	keyboardLayout = func(context.Context) waylandLayout { return l }
	t.Cleanup(func() { keyboardLayout = before })
}

type remotePart inputPortal

func (r *remotePart) CreateSession(sender dbus.Sender, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	handle, err := r.portal.CreateSession(sender, options)
	r.portal.mu.Lock()
	session := r.portal.session
	r.portal.mu.Unlock()
	r.mu.Lock()
	r.session, r.wanted, r.offered = session, false, false
	r.mu.Unlock()
	return handle, err
}

func (r *remotePart) SelectDevices(sender dbus.Sender, session dbus.ObjectPath, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	r.mu.Lock()
	r.asked, _ = options["types"].Value().(uint32)
	r.persist, _ = options["persist_mode"].Value().(uint32)
	r.mu.Unlock()
	// The same bookkeeping of tokens as for pictures; the display comes after.
	return r.portal.SelectSources(sender, session, map[string]dbus.Variant{
		"handle_token": options["handle_token"], "persist_mode": options["persist_mode"],
		"restore_token": orEmpty(options["restore_token"]),
	})
}

func orEmpty(v dbus.Variant) dbus.Variant {
	if v.Value() == nil {
		return dbus.MakeVariant("")
	}
	return v
}

func (r *remotePart) Start(sender dbus.Sender, session dbus.ObjectPath, parent string, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	r.mu.Lock()
	extra := map[string]dbus.Variant{"devices": dbus.MakeVariant(r.asked), "clipboard_enabled": dbus.MakeVariant(r.clipboard && r.wanted)}
	if r.refuse {
		extra["devices"] = dbus.MakeVariant(uint32(0))
	}
	r.mu.Unlock()
	r.portal.mu.Lock()
	r.portal.lastPersistMode = r.persist
	r.portal.extra, r.portal.noStreams = extra, r.noDisplay
	r.portal.mu.Unlock()
	return r.portal.Start(sender, session, parent, options)
}

func (r *remotePart) note(event string) {
	r.mu.Lock()
	r.events = append(r.events, event)
	hook := r.onNotify
	r.mu.Unlock()
	if hook != nil {
		hook(event)
	}
}

func (r *remotePart) NotifyPointerMotionAbsolute(session dbus.ObjectPath, _ map[string]dbus.Variant, stream uint32, x, y float64) *dbus.Error {
	r.note(fmt.Sprintf("move %d %v %v", stream, x, y))
	return nil
}

func (r *remotePart) press(what string, state uint32) {
	if what == "key 0xffffff" {
		return // no key at all, see makeKeyboard
	}
	r.mu.Lock()
	if state == 1 {
		r.held[what]++
	} else {
		r.held[what]--
	}
	r.mu.Unlock()
	r.note(fmt.Sprintf("%s %d", what, state))
}

func (r *remotePart) NotifyPointerButton(_ dbus.ObjectPath, _ map[string]dbus.Variant, button int32, state uint32) *dbus.Error {
	r.press(fmt.Sprintf("button %#x", button), state)
	return nil
}

func (r *remotePart) NotifyPointerAxisDiscrete(_ dbus.ObjectPath, _ map[string]dbus.Variant, axis uint32, steps int32) *dbus.Error {
	r.note(fmt.Sprintf("wheel %d %d", axis, steps))
	return nil
}

func (r *remotePart) NotifyKeyboardKeysym(_ dbus.ObjectPath, _ map[string]dbus.Variant, sym int32, state uint32) *dbus.Error {
	r.press(fmt.Sprintf("key %#x", sym), state)
	r.mu.Lock()
	paste := sym == 'v' && state == 1 && r.held["key 0xffe3"] > 0 && r.takes && r.offered
	r.mu.Unlock()
	if paste {
		r.request()
	}
	return nil
}

// request asks Dotway for the text, as Mutter does for a program that pastes.
func (r *remotePart) request() {
	r.mu.Lock()
	r.serial++
	serial, session := r.serial, r.session
	r.mu.Unlock()
	_ = r.conn.Emit(portalDesktopPath, portalClipboard+".SelectionTransfer", session, clipboardText[0], serial)
}

type clipboardPart inputPortal

func (c *clipboardPart) RequestClipboard(dbus.ObjectPath, map[string]dbus.Variant) *dbus.Error {
	c.mu.Lock()
	c.wanted = true
	kinds, session := c.kinds, c.session
	c.mu.Unlock()
	_ = c.conn.Emit(portalDesktopPath, portalClipboard+".SelectionOwnerChanged", session, map[string]dbus.Variant{
		"mime_types": dbus.MakeVariant(struct{ Kinds []string }{kinds}), "session_is_owner": dbus.MakeVariant(false),
	})
	return nil
}

func (c *clipboardPart) SetSelection(dbus.ObjectPath, map[string]dbus.Variant) *dbus.Error {
	c.mu.Lock()
	c.offered, c.own = true, true
	session := c.session
	c.mu.Unlock()
	_ = c.conn.Emit(portalDesktopPath, portalClipboard+".SelectionOwnerChanged", session, map[string]dbus.Variant{
		"mime_types": dbus.MakeVariant(struct{ Kinds []string }{clipboardText}), "session_is_owner": dbus.MakeVariant(true),
	})
	(*remotePart)(c).request() // GNOME keeps a copy of every clipboard
	return nil
}

func (c *clipboardPart) SelectionWrite(_ dbus.ObjectPath, serial uint32) (dbus.UnixFD, *dbus.Error) {
	from, to, err := os.Pipe()
	if err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	c.mu.Lock()
	c.waiting[serial] = from
	c.mu.Unlock()
	go func() { time.Sleep(time.Second); _ = to.Close() }() // the bus sends a copy
	return dbus.UnixFD(to.Fd()), nil
}

func (c *clipboardPart) SelectionWriteDone(_ dbus.ObjectPath, serial uint32, ok bool) *dbus.Error {
	c.mu.Lock()
	from, control := c.waiting[serial], c.held["key 0xffe3"] > 0
	c.mu.Unlock()
	raw := make([]byte, 1<<16)
	n, _ := from.Read(raw)
	c.mu.Lock()
	defer c.mu.Unlock()
	if control {
		c.pasted += string(raw[:n])
	} else {
		c.content = string(raw[:n])
	}
	return nil
}

// copied: another program puts a text there.
func (c *clipboardPart) copied(text string) {
	c.mu.Lock()
	c.own, c.content = false, text
	session := c.session
	c.mu.Unlock()
	_ = c.conn.Emit(portalDesktopPath, portalClipboard+".SelectionOwnerChanged", session, map[string]dbus.Variant{
		"mime_types": dbus.MakeVariant(struct{ Kinds []string }{[]string{"UTF8_STRING"}}), "session_is_owner": dbus.MakeVariant(false),
	})
}

func (c *clipboardPart) SelectionRead(_ dbus.ObjectPath, kind string) (dbus.UnixFD, *dbus.Error) {
	c.mu.Lock()
	if c.own {
		c.ownRead++
		c.mu.Unlock()
		return 0, dbus.MakeFailedError(errors.New("Tried to read own selection"))
	}
	c.mu.Unlock()
	from, to, err := os.Pipe()
	if err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	c.mu.Lock()
	_, _ = io.WriteString(to, c.content)
	c.mu.Unlock()
	_ = to.Close()
	go func() { time.Sleep(time.Second); _ = from.Close() }()
	return dbus.UnixFD(from.Fd()), nil
}

func (p *inputPortal) log() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.events, "; ")
}

// with keeps the answering side of the portal out while a test changes it.
func (p *inputPortal) with(change func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.portal.mu.Lock()
	defer p.portal.mu.Unlock()
	change()
}

type inputSeen struct {
	asked, persist      uint32
	wanted, offered     bool
	pasted, content     string
	dialogs, remembered int
}

func (p *inputPortal) seen() (now inputSeen) {
	p.with(func() {
		now = inputSeen{p.asked, p.persist, p.wanted, p.offered, p.pasted, p.content, p.portal.dialogs, len(p.portal.remembered)}
	})
	return now
}

func (p *inputPortal) nothingHeld() {
	p.t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for what, n := range p.held {
		if n != 0 {
			p.t.Errorf("%s is still down (%d)", what, n)
		}
	}
}

func (p *inputPortal) owner() ScreenShareOwner {
	return ScreenShareOwner{File: filepath.Join(p.t.TempDir(), "dotway", "input-share.json"), Device: "device", Actor: "owner", ComputerUse: 7}
}

func (p *inputPortal) client() *dbus.Conn {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = conn.Close() })
	return conn
}

const both = InputPointer | InputKeyboard

func (p *inputPortal) ask(conn *dbus.Conn, owner ScreenShareOwner, devices InputDevices) *waylandHeldInput {
	p.t.Helper()
	held, err := askWaylandInput(p.t.Context(), conn, owner, devices, alwaysUnlocked)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = held.Close() })
	return held
}

func TestInputShareIsAskedOnceAndRestoredAfterwards(t *testing.T) {
	p := newInputPortal(t)
	conn, owner := p.client(), p.owner()
	held := p.ask(conn, owner, both)
	if !held.Remembered() || held.Grant().Devices != both || !held.Grant().Clipboard || p.seen().asked != 3 || p.seen().persist != 2 {
		t.Fatalf("%+v %+v", held.Grant(), p.seen())
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	grant, ok := x11{}.RememberedInputShare(owner)
	if !ok || grant.Devices != both || grant.Since.IsZero() {
		t.Fatalf("%+v %v", grant, ok)
	}
	info, err := os.Stat(owner.File)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
	for i := range 3 {
		s, err := restoreWaylandInput(t.Context(), conn, owner, false)
		if err != nil {
			t.Fatalf("restore %d: %v", i, err)
		}
		if s.grant.Since != grant.Since || s.Display().Bounds != (Bounds{X: 10, Y: 20, Width: 1920, Height: 1080}) {
			t.Fatalf("%+v %+v", s.grant, s.Display())
		}
		_ = s.Close()
	}
	if p.seen().dialogs != 1 {
		t.Fatalf("%d dialogs", p.seen().dialogs)
	}
	// The dialog shared the display too. An older permission was asked
	// for input only and stays that; one for pictures never allows input.
	if !grant.Pictures {
		t.Fatal("the display of that dialog cannot be seen")
	}
	older := screenShareRecord{Schema: 1, Scope: inputShareScope, Device: "device", Actor: "owner", UID: os.Getuid(), ComputerUse: 7, Token: "0f0e0d0c-0000", Devices: 3}
	if err := writeScreenShare(owner.File, older); err != nil {
		t.Fatal(err)
	}
	if grant, ok := (x11{}).RememberedInputShare(owner); !ok || grant.Pictures {
		t.Fatal("an older input permission allows pictures, or nothing at all")
	}
	if _, ok := (x11{}).RememberedScreenShare(owner); ok {
		t.Fatal("an older input permission allows pictures")
	}
	if _, err := restoreWaylandInput(t.Context(), conn, owner, true); !errors.Is(err, ErrInputShareAgain) {
		t.Fatal(err)
	}
	picture := screenShareRecord{Schema: 1, Scope: screenShareScope, Device: "device", Actor: "owner", UID: os.Getuid(), ComputerUse: 7, Token: "0f0e0d0c-0000", Devices: 3}
	if err := writeScreenShare(owner.File, picture); err != nil {
		t.Fatal(err)
	}
	if _, ok := (x11{}).RememberedInputShare(owner); ok {
		t.Fatal("the screen permission allows input")
	}
}

func TestInputShareBelongsToOneOwner(t *testing.T) {
	p := newInputPortal(t)
	conn, owner := p.client(), p.owner()
	_ = p.ask(conn, owner, InputPointer).Close()
	for name, change := range map[string]func(*ScreenShareOwner){
		"device": func(o *ScreenShareOwner) { o.Device = "other" }, "actor": func(o *ScreenShareOwner) { o.Actor = "other" },
		"switch": func(o *ScreenShareOwner) { o.ComputerUse++ }, "sign-in": func(o *ScreenShareOwner) { o.Enrollment = "new" },
	} {
		other := owner
		change(&other)
		if _, ok := (x11{}).RememberedInputShare(other); ok {
			t.Errorf("another %s uses the permission", name)
		}
		if _, err := restoreWaylandInput(t.Context(), conn, other, false); !errors.Is(err, ErrInputShareAgain) {
			t.Errorf("another %s: %v", name, err)
		}
	}
}

type requestPart struct {
	p      *inputPortal
	closed chan string
}

func (r requestPart) Close() *dbus.Error {
	time.Sleep(50 * time.Millisecond) // as a dialog that goes away
	r.p.portal.mu.Lock()
	defer r.p.portal.mu.Unlock()
	r.closed <- fmt.Sprintf("request, %d sessions closed", r.p.portal.closeCount)
	return nil
}

func TestInputShareRefusals(t *testing.T) {
	t.Run("Cancel", func(t *testing.T) {
		p := newInputPortal(t)
		p.portal.setResponse("Start", 1)
		owner := p.owner()
		if _, err := askWaylandInput(t.Context(), p.client(), owner, both, alwaysUnlocked); !errors.Is(err, ErrConsentRequired) || errors.Is(err, ErrInteractionOff) {
			t.Fatal(err)
		}
		if _, err := os.Stat(owner.File); err == nil {
			t.Fatal("something was stored")
		}
		eventuallyClosed(t, p.portal)
	})
	t.Run("nobody answers", func(t *testing.T) {
		p := newInputPortal(t)
		p.portal.setSilent("Start")
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		// The dialog of GNOME for input ends with its request only, and has to
		// be gone before the session ends.
		var order []string
		closed := make(chan string, 4)
		p.with(func() {
			p.portal.onRequest = func(handle dbus.ObjectPath) {
				_ = p.conn.Export(requestPart{p, closed}, handle, portalRequestIface)
			}
		})
		if _, err := askWaylandInput(ctx, p.client(), p.owner(), both, alwaysUnlocked); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		eventuallyClosed(t, p.portal)
		close(closed)
		for what := range closed {
			order = append(order, what)
		}
		if len(order) != 1 || order[0] != "request, 0 sessions closed" {
			t.Fatalf("%q", order)
		}
	})
	t.Run("Share without Allow Remote Interaction", func(t *testing.T) {
		p := newInputPortal(t)
		p.with(func() { p.refuse = true })
		conn, owner := p.client(), p.owner()
		held := p.ask(conn, owner, both)
		if g := held.Grant(); g.Devices != 0 || g.Clipboard || !g.Pictures || !held.Remembered() {
			t.Fatalf("%+v", g)
		}
		if err := held.session.Button(t.Context(), "left", true); !errors.Is(err, ErrInputNotSent) || p.log() != "" {
			t.Fatalf("input without the switch: %v %s", err, p.log())
		}
		_ = held.Close()
		if _, err := restoreWaylandInput(t.Context(), conn, owner, false); !errors.Is(err, ErrInputShareAgain) {
			t.Fatal("input can be restored:", err)
		}
		if _, err := os.Stat(owner.File); err != nil {
			t.Fatal("the refused try spent the permission")
		}
	})
	t.Run("no display", func(t *testing.T) {
		p := newInputPortal(t)
		p.with(func() { p.noDisplay = true })
		owner := p.owner()
		if _, err := askWaylandInput(t.Context(), p.client(), owner, both, alwaysUnlocked); !errors.Is(err, ErrNoDisplayChosen) || !errors.Is(err, ErrConsentRequired) {
			t.Fatal("input without a display:", err)
		}
		if _, err := os.Stat(owner.File); err == nil {
			t.Fatal("something was stored")
		}
	})
	t.Run("locked while the dialog is open", func(t *testing.T) {
		p := newInputPortal(t)
		owner, calls := p.owner(), 0
		_, err := askWaylandInput(t.Context(), p.client(), owner, both, func(context.Context) error {
			if calls++; calls > 1 {
				return ErrProtectedSurface
			}
			return nil
		})
		if !errors.Is(err, ErrProtectedSurface) || p.seen().remembered != 0 {
			t.Fatalf("%v, remembered %v", err, p.seen())
		}
	})
	t.Run("without the tick", func(t *testing.T) {
		p := newInputPortal(t)
		p.portal.setTick(false)
		owner := p.owner()
		held := p.ask(p.client(), owner, both)
		if _, ok := (x11{}).RememberedInputShare(owner); ok || held.Remembered() {
			t.Fatal("remembered without the tick")
		}
	})
	t.Run("GNOME no longer accepts it", func(t *testing.T) {
		p := newInputPortal(t)
		conn, owner := p.client(), p.owner()
		_ = p.ask(conn, owner, both).Close()
		p.portal.mu.Lock()
		clear(p.portal.remembered)
		p.portal.mu.Unlock()
		p.portal.setSilent("Start") // the dialog stays open
		started := time.Now()
		if _, err := restoreWaylandInput(t.Context(), conn, owner, false); !errors.Is(err, ErrInputShareAgain) || time.Since(started) > 4*time.Second {
			t.Fatal(err)
		}
	})
	t.Run("forgotten", func(t *testing.T) {
		p := newInputPortal(t)
		conn, owner := p.client(), p.owner()
		_ = p.ask(conn, owner, both).Close()
		forgetWaylandInput(t.Context(), conn, owner.File)
		if _, err := os.Stat(owner.File); err == nil || p.seen().remembered != 0 {
			t.Fatal("still there")
		}
	})
}

func TestInputSessionSendsWhatWasAllowed(t *testing.T) {
	p := newInputPortal(t)
	s := p.ask(p.client(), p.owner(), both).session
	ctx := t.Context()
	if err := errors.Join(s.Move(ctx, 110, 220), s.Button(ctx, "left", true), s.Button(ctx, "left", false), s.Scroll(ctx, 0, -2),
		s.Key(ctx, KeyChord{Mods: ModCtrl | ModShift, Key: "s"})); err != nil {
		t.Fatal(err)
	}
	if way, err := s.Type(ctx, "aB", KeyChord{}); err != nil || way.Way != "keys" {
		t.Fatal(way, err)
	}
	want := "move 77 100 200; move 77 100 200; button 0x110 1; button 0x110 0; wheel 0 1; wheel 0 1; " +
		"key 0xffe3 1; key 0xffe1 1; key 0x73 1; key 0x73 0; key 0xffe1 0; key 0xffe3 0; key 0x61 1; key 0x61 0; key 0x42 1; key 0x42 0"
	if got := p.log(); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	p.nothingHeld()
	for _, at := range [][2]int{{9, 30}, {1930, 30}, {30, 1100}} {
		if err := s.Move(ctx, at[0], at[1]); !errors.Is(err, ErrInputNotSent) {
			t.Errorf("%v is on another display: %v", at, err)
		}
	}
	if got := p.log(); got != want {
		t.Fatal("something was sent after all")
	}
}

func TestInputSessionKeepsToTheAllowedDevices(t *testing.T) {
	p := newInputPortal(t)
	s := p.ask(p.client(), p.owner(), InputPointer).session
	if now := p.seen(); now.asked != uint32(InputPointer) || now.wanted {
		t.Fatalf("the dialog asked for %d, clipboard %v", now.asked, now.wanted)
	}
	if err := s.Key(t.Context(), KeyChord{Key: "a"}); !errors.Is(err, ErrInputNotSent) || !errors.Is(err, ErrConsentRequired) {
		t.Fatal(err)
	}
	if _, err := s.Type(t.Context(), "a", KeyChord{}); !errors.Is(err, ErrInputNotSent) {
		t.Fatal(err)
	}
	if p.log() != "" {
		t.Fatal(p.log())
	}
}

func TestInputSessionStops(t *testing.T) {
	t.Run("Stop in the middle of a text", func(t *testing.T) {
		p := newInputPortal(t)
		s := p.ask(p.client(), p.owner(), both).session
		ctx, stop := context.WithCancel(t.Context())
		var n atomic.Int32
		p.with(func() {
			p.onNotify = func(string) {
				if n.Add(1) == 5 { // the third letter is down
					stop()
				}
			}
		})
		_, err := s.Type(ctx, strings.Repeat("x", typingLimit), KeyChord{})
		if err == nil || errors.Is(err, ErrInputNotSent) {
			t.Fatalf("a part was sent: %v", err)
		}
		_ = s.Close()
		if p.nothingHeld(); n.Load() > 8 {
			t.Fatalf("%d events after Stop", n.Load())
		}
	})
	t.Run("a check says no before the first event", func(t *testing.T) {
		p := newInputPortal(t)
		s := p.ask(p.client(), p.owner(), both).session
		ctx := WithInputCheck(t.Context(), func(context.Context, *image.Point) error { return ErrComputerUseDisabled })
		if err := s.Move(ctx, 100, 100); !errors.Is(err, ErrInputNotSent) || !errors.Is(err, ErrComputerUseDisabled) || p.log() != "" {
			t.Fatal(err, p.log())
		}
	})
	t.Run("ended in GNOME", func(t *testing.T) {
		p := newInputPortal(t)
		s := p.ask(p.client(), p.owner(), both).session
		if err := s.Button(t.Context(), "left", true); err != nil {
			t.Fatal(err)
		}
		_ = p.conn.Emit(s.session, portalSessionIface+".Closed", map[string]dbus.Variant{})
		select {
		case <-s.Ended():
		case <-time.After(2 * time.Second):
			t.Fatal("not noticed")
		}
		if err := s.Move(t.Context(), 100, 100); !errors.Is(err, ErrInputNotSent) {
			t.Fatal(err)
		}
	})
	t.Run("closing lets go", func(t *testing.T) {
		p := newInputPortal(t)
		s := p.ask(p.client(), p.owner(), both).session
		if err := s.Button(t.Context(), "left", true); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		p.nothingHeld()
	})
}

func TestInputTextThroughTheClipboard(t *testing.T) {
	paste := KeyChord{Mods: ModCtrl, Key: "v"}
	text := "Xin chào anh Lập, 你好 🙂"
	t.Run("what was there comes back", func(t *testing.T) {
		p := newInputPortal(t)
		p.with(func() { p.kinds, p.content = []string{"text/plain;charset=utf-8", "UTF8_STRING"}, "của anh Lập" })
		s := p.ask(p.client(), p.owner(), both).session
		way, err := s.Type(t.Context(), text, paste)
		if err != nil || way.Way != "clipboard" || way.ClipboardLost {
			t.Fatal(way, err)
		}
		if now := p.seen(); now.pasted != text || now.content != "của anh Lập" {
			t.Fatalf("pasted %q, left %q", now.pasted, now.content)
		}
		p.nothingHeld()
	})
	// Found on a real GNOME: the second text of a session ended the portal of
	// GNOME, because Dotway read its own clipboard.
	t.Run("one text after the other", func(t *testing.T) {
		p := newInputPortal(t)
		p.with(func() { p.kinds, p.content = []string{"UTF8_STRING"}, "của anh Lập" })
		s := p.ask(p.client(), p.owner(), both).session
		for i := range 3 {
			if way, err := s.Type(t.Context(), text, paste); err != nil || way.ClipboardLost {
				t.Fatal(i, way, err)
			}
		}
		if now := p.seen(); now.pasted != strings.Repeat(text, 3) || now.content != "của anh Lập" {
			t.Fatalf("pasted %q, left %q", now.pasted, now.content)
		}
		// Until the session ends the person pastes out of it, too.
		p.with(func() { p.content = "" })
		(*remotePart)(p).request()
		time.Sleep(50 * time.Millisecond)
		if now := p.seen(); now.content != "của anh Lập" {
			t.Fatalf("the person would paste %q", now.content)
		}
		// Then the person copies something else.
		(*clipboardPart)(p).copied("chép sau")
		time.Sleep(50 * time.Millisecond)
		if way, err := s.Type(t.Context(), text, paste); err != nil || way.ClipboardLost {
			t.Fatal(way, err)
		}
		if now := p.seen(); now.content != "chép sau" {
			t.Fatalf("left %q", now.content)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.ownRead != 0 {
			t.Fatalf("read its own clipboard %d times", p.ownRead)
		}
	})
	t.Run("a picture cannot come back", func(t *testing.T) {
		p := newInputPortal(t)
		p.with(func() { p.kinds = []string{"image/png"} })
		s := p.ask(p.client(), p.owner(), both).session
		if way, err := s.Type(t.Context(), text, paste); err != nil || !way.ClipboardLost {
			t.Fatal(way, err)
		}
	})
	t.Run("a long text", func(t *testing.T) {
		p := newInputPortal(t)
		s := p.ask(p.client(), p.owner(), both).session
		long := strings.Repeat("dotway ", 100)
		if way, err := s.Type(t.Context(), long, paste); err != nil || way.Way != "clipboard" || p.seen().pasted != long {
			t.Fatal(way, err, len(p.seen().pasted))
		}
	})
	t.Run("a password is not touched", func(t *testing.T) {
		p := newInputPortal(t)
		p.with(func() { p.kinds, p.content = []string{"text/plain", secretHint}, "secret" })
		s := p.ask(p.client(), p.owner(), both).session
		if _, err := s.Type(t.Context(), text, paste); !errors.Is(err, ErrInputNotSent) || strings.Contains(err.Error(), "secret\"") {
			t.Fatal(err)
		}
		if p.seen().offered || p.log() != "" {
			t.Fatal("the clipboard was changed")
		}
	})
	t.Run("not allowed in the dialog", func(t *testing.T) {
		p := newInputPortal(t)
		p.with(func() { p.clipboard = false })
		s := p.ask(p.client(), p.owner(), both).session
		if _, err := s.Type(t.Context(), text, paste); !errors.Is(err, ErrInputNotSent) || !strings.Contains(err.Error(), "TEXT_NEEDS_CLIPBOARD") || p.log() != "" {
			t.Fatal(err, p.log())
		}
		if _, err := s.Type(t.Context(), "plain", paste); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("nobody takes it", func(t *testing.T) {
		p := newInputPortal(t)
		p.with(func() { p.takes = false })
		s := p.ask(p.client(), p.owner(), both).session
		if _, err := s.Type(t.Context(), text, paste); !errors.Is(err, ErrTextNotTaken) || errors.Is(err, ErrInputNotSent) {
			t.Fatal(err)
		}
	})
	t.Run("an input method would change plain keys", func(t *testing.T) {
		p := newInputPortal(t)
		setLayout(t, waylandLayout{name: "Unikey", latin: true})
		s := p.ask(p.client(), p.owner(), both).session
		if way, err := s.Type(t.Context(), "as", paste); err != nil || way.Way != "clipboard" || p.seen().pasted != "as" {
			t.Fatal(way, err, p.seen().pasted)
		}
	})
}

func TestGuardedWindows(t *testing.T) {
	for _, tc := range []struct {
		process, role string
		foreign, want bool
	}{
		{"xdg-desktop-portal-gnome", "frame", false, true}, {"xdg-desktop-portal-gtk", "file chooser", false, false},
		{"dotway-desktop", "frame", false, true}, {"gcr-prompter", "dialog", false, true}, {"keepassxc", "frame", false, true},
		{"chrome", "frame", false, false}, {"gjs", "frame", false, false}, {"gjs", "frame", true, true},
	} {
		if got := guardedWindow(tc.process, tc.role, tc.foreign) != ""; got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}
}

func TestInputStaysClosedOnAnotherDesktop(t *testing.T) {
	newInputPortal(t)
	onGNOME(t, true)
	unmarked := t.Context()
	if (x11{}).InputShareRoute(unmarked) {
		t.Fatal("a call without the mark reaches the input route")
	}
	onGNOME(t, false)
	marked := WithPortalInput(unmarked)
	if (x11{}).InputShareRoute(marked) {
		t.Fatal("open on another desktop")
	}
	if _, err := (x11{}).AskInputShare(marked, ScreenShareOwner{}, both); err == nil {
		t.Fatal("asked")
	}
	if _, err := (x11{}).OpenInput(marked, ScreenShareOwner{}, nil); err == nil {
		t.Fatal("opened")
	}
	if !slices.Contains(both.Names(), "mouse") {
		t.Fatal(both.Names())
	}
}
