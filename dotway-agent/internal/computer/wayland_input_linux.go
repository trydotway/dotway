//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

// Mouse and keyboard on GNOME Wayland go through the RemoteDesktop portal. The
// person chooses the display there and turns "Allow Remote Interaction" on. That
// dialog shares the display as well, so its consent is good for pictures
// of it too, and one dialog is enough for everything. Consents from before are kept
// as they were given: inputShareScope is for input only, and a token of the
// ScreenCast dialog never for input.
const (
	inputShareScope     = "one-monitor-input"
	portalClipboard     = "org.freedesktop.portal.Clipboard"
	waylandInputClosing = 2 * time.Second
)

var _ InputShares = x11{}

func (x11) InputShareRoute(ctx context.Context) bool {
	return waylandSession() && waylandInputRoute(ctx)
}

func (x11) RememberedInputShare(owner ScreenShareOwner) (InputGrant, bool) {
	record, err := readScreenShare(owner.File)
	return record.grant(), err == nil && record.allowsInput(owner)
}

func (r screenShareRecord) grant() InputGrant {
	return InputGrant{Devices: InputDevices(r.Devices), Clipboard: r.Clipboard, Pictures: r.Scope == controlShareScope, Since: r.Since}
}

func (r screenShareRecord) allowsInput(o ScreenShareOwner) bool {
	devices := InputDevices(r.Devices)
	return (r.of(o, inputShareScope) || r.of(o, controlShareScope)) && devices != 0 && devices&^inputDevices == 0
}

// InputShareFile reports a stored consent for input without its token.
func InputShareFile(path string) (device string, grant InputGrant, used time.Time, ok bool) {
	record, err := readScreenShare(path)
	if err != nil || record.Schema != screenShareSchema || record.Scope != inputShareScope && record.Scope != controlShareScope || record.UID != os.Getuid() {
		return "", InputGrant{}, time.Time{}, false
	}
	return record.Device, record.grant(), record.Used, true
}

func (x11) AskInputShare(ctx context.Context, owner ScreenShareOwner, devices InputDevices) (HeldInputShare, error) {
	if !waylandSession() || !waylandInputRoute(ctx) || os.Geteuid() == 0 || devices == 0 || devices&^inputDevices != 0 {
		return nil, fmt.Errorf("%w: this desktop has no dialog that allows input for Dotway", ErrUnavailable)
	}
	conn, err := dbus.SessionBus()
	if err != nil {
		return nil, fmt.Errorf("%w: Wayland session D-Bus is unavailable", ErrUnavailable)
	}
	held, err := askWaylandInput(ctx, conn, owner, devices, waylandUnlocked)
	if err != nil {
		return nil, err // never a nil inside of an interface
	}
	return held, nil
}

func askWaylandInput(ctx context.Context, conn *dbus.Conn, owner ScreenShareOwner, devices InputDevices, unlocked func(context.Context) error) (*waylandHeldInput, error) {
	if err := unlocked(ctx); err != nil {
		return nil, err
	}
	forgetWaylandInput(ctx, conn, owner.File)
	since := time.Now()
	session, err := openWaylandInput(ctx, conn, inputRequest{devices: devices, pictures: true, renewed: func(token string, got InputGrant) error {
		got.Since = since
		return keepInputShare(owner, got, token)
	}})
	if err == nil {
		session.grant.Since = since
		if err = unlocked(ctx); err == nil {
			return &waylandHeldInput{session: session}, nil
		}
		_ = session.Close()
	}
	forgetWaylandInput(context.WithoutCancel(ctx), conn, owner.File)
	return nil, err
}

type waylandHeldInput struct {
	mu      sync.Mutex
	session *waylandInput
}

func (h *waylandHeldInput) Remembered() bool  { return h.session.restore != "" }
func (h *waylandHeldInput) Grant() InputGrant { return h.session.grant }
func (h *waylandHeldInput) Close() error      { return h.session.Close() }

func keepInputShare(owner ScreenShareOwner, grant InputGrant, token string) error {
	scope := inputShareScope
	if grant.Pictures {
		scope = controlShareScope
	}
	record := screenShareRecord{
		Schema: screenShareSchema, Scope: scope, Device: owner.Device, Actor: owner.Actor, UID: os.Getuid(),
		ComputerUse: owner.ComputerUse, Enrollment: owner.Enrollment, Since: grant.Since.UTC(), Used: time.Now().UTC(), Token: token,
		Devices: uint32(grant.Devices), Clipboard: grant.Clipboard,
	}
	if !record.allowsInput(owner) && !record.showsDisplay(owner) {
		return fmt.Errorf("%w: the input permission has no owner", ErrUnavailable)
	}
	if err := writeScreenShare(owner.File, record); err != nil {
		return fmt.Errorf("%w: the input permission could not be stored", ErrUnavailable)
	}
	return nil
}

func (x11) OpenInput(ctx context.Context, owner ScreenShareOwner, held HeldInputShare) (InputSession, error) {
	if !waylandSession() || !waylandInputRoute(ctx) || os.Geteuid() == 0 {
		return nil, fmt.Errorf("%w: input is not available on this desktop", ErrUnavailable)
	}
	if err := waylandUnlocked(ctx); err != nil {
		return nil, err
	}
	if given, ok := held.(*waylandHeldInput); ok && given != nil {
		if signalledInput(given.session) {
			return nil, ErrInputShareAgain
		}
		return given.session, nil
	}
	conn, err := dbus.SessionBus()
	if err != nil {
		return nil, fmt.Errorf("%w: Wayland session D-Bus is unavailable", ErrUnavailable)
	}
	session, err := restoreWaylandInput(ctx, conn, owner, false)
	if err != nil {
		return nil, err
	}
	// The person can lock the screen meanwhile.
	if err := waylandUnlocked(ctx); err != nil {
		_ = session.Close()
		return nil, err
	}
	if session.grant.Pictures {
		openControls.Store(owner, session)
	}
	return session, nil
}

// openControls are the sessions in which Dotway works now. Pictures of the same
// consent come from their stream, without another session.
var openControls sync.Map // ScreenShareOwner to *waylandInput

func openControl(owner ScreenShareOwner) *waylandInput {
	value, ok := openControls.Load(owner)
	if !ok {
		return nil
	}
	s := value.(*waylandInput)
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed || signalledInput(s) {
		openControls.CompareAndDelete(owner, value)
		return nil
	}
	return s
}

// waylandControlLook bounds a picture out of a session that is open anyway. One
// that fails is taken again in a session of its own.
const waylandControlLook = 2500 * time.Millisecond

// captureWaylandControl is captureWaylandShare for the consent of the dialog that
// shares the display together with mouse and keyboard.
func captureWaylandControl(ctx context.Context, conn *dbus.Conn, source waylandPipeWireFrameSource, unlocked func(context.Context) error, region *image.Rectangle, owner ScreenShareOwner, given *waylandHeldInput) (image.Image, error) {
	if given != nil && !screenShareKept(ctx) {
		defer given.Close()
	}
	if err := unlocked(ctx); err != nil {
		return nil, err
	}
	bounded, cancel := context.WithTimeout(ctx, waylandShareLimit)
	defer cancel()
	curtain := requestedCurtain(ctx)
	defer curtain.Reveal()
	reader := curtainSource{waylandBoundedSource{source, waylandFrameLimit}, curtain}
	finish := func(s *waylandInput, img image.Image) (image.Image, error) {
		err := unlocked(bounded)
		if err == nil {
			err = bounded.Err()
		}
		if err == nil && img == nil {
			err = fmt.Errorf("%w: Wayland portal returned no frame", ErrUnavailable)
		}
		if err == nil {
			img, err = shownDisplay(ctx, img, s.streams, region)
		}
		if err != nil {
			clearFrame(img)
			return nil, err
		}
		return img, nil
	}
	if given != nil {
		img, err := given.session.look(bounded, reader)
		if err != nil {
			return nil, err
		}
		return finish(given.session, img)
	}
	if s := openControl(owner); s != nil {
		quick, done := context.WithTimeout(bounded, waylandControlLook)
		img, err := s.look(quick, reader)
		done()
		if err == nil {
			return finish(s, img)
		}
		if over := errors.Join(bounded.Err(), unlocked(bounded)); over != nil {
			return nil, over
		}
		if s.endedByDesktop() {
			return nil, err // perhaps Stop in the top bar: no other session now
		}
		log.Printf("a picture out of the open session failed and is taken again: %v", err)
	}
	s, err := restoreWaylandInput(bounded, conn, owner, true)
	if errors.Is(err, ErrInputShareAgain) {
		return nil, fmt.Errorf("%w (%v)", ErrScreenShareAgain, err)
	}
	if err != nil {
		return nil, err
	}
	defer s.Close()
	img, err := s.look(bounded, reader)
	if err != nil {
		if signalledInput(s) && ctx.Err() == nil && unlocked(ctx) == nil {
			// Stop in the top bar of GNOME takes the consent back.
			forgetWaylandShare(context.WithoutCancel(ctx), conn, owner.File)
		}
		return nil, err
	}
	return finish(s, img)
}

// look reads one frame of the display that the person shared with this session.
func (s *waylandInput) look(ctx context.Context, source waylandPipeWireFrameSource) (image.Image, error) {
	if source == nil || len(s.streams) == 0 || !s.grant.Pictures {
		return nil, fmt.Errorf("%w: this session shares no display", ErrUnavailable)
	}
	var fd dbus.UnixFD
	if err := s.conn.Object(portalDesktopName, portalDesktopPath).
		CallWithContext(ctx, portalScreenCastIface+".OpenPipeWireRemote", 0, s.session, map[string]dbus.Variant{}).Store(&fd); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("%w: ScreenCast.OpenPipeWireRemote: %v", ErrUnavailable, err)
	}
	remote := os.NewFile(uintptr(fd), "dotway-wayland-pipewire")
	if remote == nil {
		return nil, fmt.Errorf("%w: could not own PipeWire remote fd", ErrUnavailable)
	}
	defer remote.Close()
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-run.Done():
		case <-s.ended:
			cancel()
		}
	}()
	img, err := source.ReadFrame(run, remote, slices.Clone(s.streams))
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr
	} else if signalledInput(s) {
		err = fmt.Errorf("%w: the session was ended on this device", ErrUnavailable)
	}
	if err != nil {
		clearFrame(img)
		return nil, err
	}
	return img, nil
}

// PicturesOnly follows a dialog in which the person shared the display and left the
// input off, and then said that this is what they want. Later they can still allow
// the input, without losing this.
func (x11) PicturesOnly(ctx context.Context, input, screen ScreenShareOwner) error {
	conn, err := dbus.SessionBus()
	if err != nil {
		conn = nil
	}
	return keepPicturesOnly(ctx, conn, input, screen)
}

func keepPicturesOnly(ctx context.Context, conn *dbus.Conn, input, screen ScreenShareOwner) error {
	waylandShareExchange.Lock()
	defer waylandShareExchange.Unlock()
	record, err := readScreenShare(input.File)
	if err != nil || !record.showsDisplay(input) || record.Devices != 0 || !record.showsDisplay(screen) {
		return ErrScreenShareAgain
	}
	if before, err := readScreenShare(screen.File); err == nil && portalToken.MatchString(before.Token) {
		dropShareToken(ctx, conn, filepath.Dir(screen.File), before)
	}
	return os.Rename(input.File, screen.File)
}

// endedByDesktop: not Dotway has closed it.
func (s *waylandInput) endedByDesktop() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && signalledInput(s)
}

func signalledInput(s *waylandInput) bool {
	select {
	case <-s.ended:
		return true
	default:
		return false
	}
}

// restoreWaylandInput opens a session with the remembered consent: for input, or
// only for a picture.
func restoreWaylandInput(ctx context.Context, conn *dbus.Conn, owner ScreenShareOwner, picture bool) (*waylandInput, error) {
	waylandShareExchange.Lock()
	defer waylandShareExchange.Unlock()
	record, err := readScreenShare(owner.File)
	if err != nil || picture && !record.showsDisplay(owner) || !picture && !record.allowsInput(owner) {
		return nil, ErrInputShareAgain
	}
	before := record.grant()
	session, err := openWaylandInput(ctx, conn, inputRequest{
		devices: before.Devices, pictures: before.Pictures, token: record.Token, spend: func() error { return os.Remove(owner.File) },
		renewed: func(token string, got InputGrant) error {
			got.Since = before.Since
			return keepInputShare(owner, got, token)
		},
	})
	if err != nil {
		return nil, err
	}
	session.grant.Since = before.Since
	if session.grant.Devices != before.Devices {
		_ = session.Close()
		return nil, ErrInputShareAgain
	}
	return session, nil
}

func (x11) ForgetInputShare(ctx context.Context, owner ScreenShareOwner) error {
	return ForgetInputShareFile(ctx, owner.File)
}

// ForgetInputShareFile deletes the stored consent for input here and in the
// desktop.
func ForgetInputShareFile(ctx context.Context, path string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	conn, err := dbus.SessionBus()
	if err != nil {
		conn = nil
	}
	forgetWaylandInput(ctx, conn, path)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return errors.New("the stored input permission could not be deleted")
	}
	return nil
}

func forgetWaylandInput(ctx context.Context, conn *dbus.Conn, path string) {
	waylandShareExchange.Lock()
	defer waylandShareExchange.Unlock()
	record, err := readScreenShare(path)
	_ = os.Remove(path)
	if err != nil || !portalToken.MatchString(record.Token) {
		return
	}
	dropShareToken(ctx, conn, filepath.Dir(path), record)
}

// dropInputToken lets the portal delete what it remembers: it does so as soon
// as SelectDevices names the token. Nothing is started.
func dropInputToken(ctx context.Context, conn *dbus.Conn, token string) error {
	client := newWaylandScreenCastClient(conn)
	others, _ := mutterSessions(ctx, conn)
	session, err := client.remoteSession(ctx)
	if err != nil {
		return err
	}
	mutter := newMutterSession(ctx, conn, others)
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), waylandInputClosing)
		defer cancel()
		_ = conn.Object(portalDesktopName, session).CallWithContext(ctx, portalSessionIface+".Close", 0).Err
		clearMutterSessions(ctx, conn, mutter)
	}()
	choose, err := client.requestToken("dotway_in_devices_")
	if err != nil {
		return err
	}
	_, err = client.requestIface(ctx, portalRemoteDesktopIface, "SelectDevices", session, map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(choose), "types": dbus.MakeVariant(uint32(InputPointer)),
		"persist_mode": dbus.MakeVariant(uint32(0)), "restore_token": dbus.MakeVariant(token),
	})
	return err
}

func (c *waylandScreenCastClient) remoteSession(ctx context.Context) (dbus.ObjectPath, error) {
	create, err := c.requestToken("dotway_in_create_")
	if err != nil {
		return "", err
	}
	name, err := c.requestToken("dotway_in_session_")
	if err != nil {
		return "", err
	}
	created, err := c.requestIface(ctx, portalRemoteDesktopIface, "CreateSession", map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(create), "session_handle_token": dbus.MakeVariant(name),
	})
	if err != nil {
		return "", err
	}
	return waylandSessionFromResults(created)
}

type inputRequest struct {
	devices InputDevices
	// pictures: the display that the dialog shares is for pictures too. Then an
	// answer without devices is one as well.
	pictures bool
	token    string // empty asks the person
	spend    func() error
	renewed  func(token string, got InputGrant) error
}

// waylandInput is one session of the RemoteDesktop portal. Its ScreenCast
// stream says which display the positions belong to. Dotway opens it only for a
// picture, and only if the person was asked for that too.
type waylandInput struct {
	conn    *dbus.Conn
	session dbus.ObjectPath
	grant   InputGrant
	target  PortalCaptureTarget
	streams []waylandScreenCastStream
	stream  uint32
	restore string
	clip    *waylandClipboard
	mutter  []string // the session of Mutter that came with this one
	pointer bool     // Mutter has made the pointer of this session
	keys    bool     // and its keyboard
	last    atomic.Int64

	ended   chan struct{} // the desktop closed it, or Close did
	endOnce sync.Once
	stop    context.CancelFunc

	mu     sync.Mutex
	closed bool
	down   []func(context.Context) error // lets go of what is held, last first
}

func (s *waylandInput) Grant() InputGrant      { return s.grant }
func (s *waylandInput) Ended() <-chan struct{} { return s.ended }
func (s *waylandInput) Display() Display       { return Display{Bounds: s.target.Bounds, Primary: false} }
func (s *waylandInput) Sent() time.Time {
	if at := s.last.Load(); at != 0 {
		return time.UnixMicro(at)
	}
	return time.Time{}
}
func (s *waylandInput) end() { s.endOnce.Do(func() { close(s.ended) }) }

func openWaylandInput(ctx context.Context, conn *dbus.Conn, r inputRequest) (*waylandInput, error) {
	if conn == nil {
		return nil, fmt.Errorf("%w: Wayland portal connection unavailable", ErrUnavailable)
	}
	version, err := portalInterfaceVersion(ctx, conn, portalRemoteDesktopIface)
	if err != nil || version == 0 {
		return nil, fmt.Errorf("%w: xdg-desktop-portal RemoteDesktop is unavailable", ErrUnavailable)
	}
	if version < 2 && r.token != "" {
		return nil, ErrInputShareAgain
	}
	clipboard := uint32(0)
	if r.devices.Has(InputKeyboard) {
		clipboard, _ = portalInterfaceVersion(ctx, conn, portalClipboard)
	}
	client := newWaylandScreenCastClient(conn)
	others, _ := mutterSessions(ctx, conn)
	session, err := client.remoteSession(ctx)
	if err != nil {
		return nil, err
	}
	s := &waylandInput{conn: conn, session: session, ended: make(chan struct{}), mutter: newMutterSession(ctx, conn, others)}
	watch, stop := context.WithCancel(context.Background())
	s.stop = stop
	fail := func(err error) (*waylandInput, error) {
		_ = s.Close()
		return nil, err
	}
	if clipboard > 0 {
		s.clip = newWaylandClipboard(conn, session)
	}
	if err := s.watch(watch); err != nil {
		return fail(err)
	}
	devicesToken, err := client.requestToken("dotway_in_devices_")
	if err != nil {
		return fail(err)
	}
	types := r.devices
	if types == 0 {
		types = inputDevices // the portal wants a kind; the token says that none is allowed
	}
	options := map[string]dbus.Variant{"handle_token": dbus.MakeVariant(devicesToken), "types": dbus.MakeVariant(uint32(types))}
	if version >= 2 {
		options["persist_mode"] = dbus.MakeVariant(uint32(2))
	}
	caller := ctx
	again := func(err error) error {
		if caller == ctx {
			return err
		}
		if callerErr := caller.Err(); callerErr != nil {
			return callerErr
		}
		return errors.Join(ErrInputShareAgain, err)
	}
	if r.token != "" {
		options["restore_token"] = dbus.MakeVariant(r.token)
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		if err := r.spend(); err != nil {
			return fail(err)
		}
		// From here to the new token nothing may interrupt: the old one is gone.
		exchange, cancel := context.WithTimeout(context.WithoutCancel(ctx), portalRestoreLimit)
		defer cancel()
		ctx = exchange
	}
	if _, err := client.requestIface(ctx, portalRemoteDesktopIface, "SelectDevices", session, options); err != nil {
		return fail(again(err))
	}
	sourceToken, err := client.requestToken("dotway_in_source_")
	if err != nil {
		return fail(err)
	}
	// The display belongs to the same dialog and the same token. A persist mode
	// of its own is not allowed here, says the portal.
	if _, err := client.request(ctx, "SelectSources", session, map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(sourceToken), "types": dbus.MakeVariant(waylandSourceMonitor),
		"multiple": dbus.MakeVariant(false), "cursor_mode": dbus.MakeVariant(waylandCursorHidden),
	}); err != nil {
		return fail(again(err))
	}
	if s.clip != nil {
		if err := conn.Object(portalDesktopName, portalDesktopPath).
			CallWithContext(ctx, portalClipboard+".RequestClipboard", 0, session, map[string]dbus.Variant{}).Err; err != nil {
			s.clip = nil // only text of other scripts needs it
		}
	}
	startToken, err := client.requestToken("dotway_in_start_")
	if err != nil {
		return fail(err)
	}
	results, err := client.requestIface(ctx, portalRemoteDesktopIface, "Start", session, "", map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(startToken),
	})
	if err != nil {
		return fail(again(err))
	}
	ctx = caller
	granted, _ := results["devices"].Value().(uint32)
	s.grant.Devices = InputDevices(granted) & r.devices
	s.grant.Clipboard, _ = results["clipboard_enabled"].Value().(bool)
	s.grant.Clipboard = s.grant.Clipboard && s.clip != nil && s.grant.Devices.Has(InputKeyboard)
	s.grant.Pictures = r.pictures
	if token, ok := results["restore_token"].Value().(string); ok {
		s.restore = token
	}
	if s.grant.Devices != r.devices && (!r.pictures || s.grant.Devices != 0) {
		// Share without "Allow Remote Interaction" is a picture without input.
		// Dotway keeps nothing of it.
		if s.restore != "" {
			_ = dropInputToken(context.WithoutCancel(ctx), conn, s.restore)
		}
		return fail(fmt.Errorf("%w: %w", ErrUnavailable, ErrInteractionOff))
	}
	if s.restore != "" && r.renewed != nil {
		if err := r.renewed(s.restore, s.grant); err != nil {
			return fail(err)
		}
	}
	streams, err := parseWaylandPortalStreams(results["streams"].Value())
	if err != nil {
		return fail(fmt.Errorf("%w: %w", ErrUnavailable, ErrNoDisplayChosen))
	}
	s.streams = streams
	if s.target, err = waylandPortalTarget(streams); err != nil {
		return fail(err)
	}
	if s.stream = streams[0].NodeID; s.stream == 0 {
		return fail(fmt.Errorf("%w: the portal named no stream for positions", ErrUnavailable))
	}
	if signalledInput(s) {
		return fail(fmt.Errorf("%w: the input session was ended before its use", ErrUnavailable))
	}
	return s, nil
}

func (s *waylandInput) watch(ctx context.Context) error {
	signals := make(chan *dbus.Signal, 128)
	s.conn.Signal(signals)
	matches := [][]dbus.MatchOption{{
		dbus.WithMatchObjectPath(s.session), dbus.WithMatchInterface(portalSessionIface), dbus.WithMatchMember("Closed"),
	}}
	if s.clip != nil {
		matches = append(matches, []dbus.MatchOption{dbus.WithMatchObjectPath(portalDesktopPath), dbus.WithMatchInterface(portalClipboard)})
	}
	for _, match := range matches {
		if err := s.conn.AddMatchSignal(match...); err != nil {
			s.conn.RemoveSignal(signals)
			return fmt.Errorf("%w: subscribe to the input session: %v", ErrUnavailable, err)
		}
	}
	go func() {
		defer func() {
			s.conn.RemoveSignal(signals)
			for _, match := range matches {
				_ = s.conn.RemoveMatchSignal(match...)
			}
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case signal, ok := <-signals:
				if !ok {
					s.end()
					return
				}
				if signal == nil {
					continue
				}
				if signal.Path == s.session && signal.Name == portalSessionIface+".Closed" {
					s.end()
					return
				}
				if s.clip != nil {
					s.clip.signal(signal)
				}
			}
		}
	}()
	return nil
}

// Close lets go of held keys and buttons and ends the session.
func (s *waylandInput) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	down := s.down
	s.down = nil
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), waylandInputClosing)
	defer cancel()
	defer s.stop()
	defer s.end()
	if s.clip != nil {
		defer s.clip.drop()
	}
	// The badge counts no choice while Mutter has a session that could click.
	// So this returns only when Mutter has let go of it. Where the person
	// cancelled the dialog, GNOME itself would keep it.
	defer clearMutterSessions(ctx, s.conn, s.mutter)
	if signalledInput(s) {
		return nil // the desktop let go of everything itself
	}
	var err error
	for i := len(down) - 1; i >= 0; i-- {
		err = errors.Join(err, down[i](ctx))
	}
	return errors.Join(err, s.conn.Object(portalDesktopName, s.session).CallWithContext(ctx, portalSessionIface+".Close", 0).Err)
}

func inputNotSent(err error) error { return fmt.Errorf("%w: %w", ErrInputNotSent, err) }

// notify sends one event. The checks of the caller (Stop, lock, revoked grant,
// the person's own input) run right before it.
func (s *waylandInput) notify(ctx context.Context, need InputDevices, method string, args ...any) error {
	if !s.grant.Devices.Has(need) {
		return inputNotSent(fmt.Errorf("%w: the person did not allow this kind of input", ErrConsentRequired))
	}
	if signalledInput(s) {
		return inputNotSent(fmt.Errorf("%w: the input session was ended on this device", ErrUnavailable))
	}
	if err := checkInput(ctx, nil); err != nil {
		return inputNotSent(err)
	}
	return s.send(ctx, method, args...)
}

func (s *waylandInput) send(ctx context.Context, method string, args ...any) error {
	defer func() { s.last.Store(time.Now().UnixMicro()) }()
	call := append([]any{s.session, map[string]dbus.Variant{}}, args...)
	err := s.conn.Object(portalDesktopName, portalDesktopPath).CallWithContext(ctx, portalRemoteDesktopIface+"."+method, 0, call...).Err
	var refused dbus.Error
	if errors.As(err, &refused) {
		return inputNotSent(fmt.Errorf("%w: the portal refused the input: %s", ErrUnavailable, refused.Name))
	}
	if err != nil {
		return fmt.Errorf("the input could not be confirmed: %w", err)
	}
	return nil
}

func (s *waylandInput) Move(ctx context.Context, x, y int) error {
	b := s.target.Bounds
	if x < b.X || y < b.Y || x >= b.X+b.Width || y >= b.Y+b.Height {
		return inputNotSent(fmt.Errorf("the position is outside the display that the person chose"))
	}
	move := func() error {
		return s.notify(ctx, InputPointer, "NotifyPointerMotionAbsolute", s.stream, float64(x-b.X), float64(y-b.Y))
	}
	if err := move(); err != nil || s.pointer {
		return err
	}
	// The first motion only makes the pointer of this session, and Mutter can
	// lose it. A click without the second one would land where the pointer was.
	s.pointer = true
	pause(ctx, 80*time.Millisecond)
	return partly(move(), true)
}

// makeKeyboard lets Mutter make the keyboard of this session before the first
// key, which programs would miss. VoidSymbol is on no keyboard: Mutter makes
// the device, finds no key for it and sends nothing.
func (s *waylandInput) makeKeyboard(ctx context.Context) error {
	if s.keys {
		return nil
	}
	for _, state := range []uint32{waylandKeyPressed, waylandKeyReleased} {
		if err := s.notify(ctx, InputKeyboard, "NotifyKeyboardKeysym", int32(0xffffff), state); err != nil {
			return err
		}
	}
	s.keys = true
	pause(ctx, 80*time.Millisecond)
	return nil
}

// hold sends a press and remembers how to take it back.
func (s *waylandInput) hold(ctx context.Context, need InputDevices, method string, code int32) error {
	if need == InputKeyboard {
		if err := s.makeKeyboard(ctx); err != nil {
			return err
		}
	}
	release := func(ctx context.Context) error { return s.send(ctx, method, code, uint32(0)) }
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return inputNotSent(ErrUnavailable)
	}
	s.down = append(s.down, release)
	s.mu.Unlock()
	err := s.notify(ctx, need, method, code, uint32(1))
	if errors.Is(err, ErrInputNotSent) {
		s.mu.Lock()
		if n := len(s.down); n > 0 {
			s.down = s.down[:n-1]
		}
		s.mu.Unlock()
	}
	return err
}

// release takes the last press back. It works after the call was cancelled:
// nothing may stay held down.
func (s *waylandInput) release(ctx context.Context) error {
	s.mu.Lock()
	n := len(s.down)
	if n == 0 {
		s.mu.Unlock()
		return nil
	}
	last := s.down[n-1]
	s.down = s.down[:n-1]
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), waylandInputClosing)
	defer cancel()
	return last(ctx)
}

func (s *waylandInput) Button(ctx context.Context, button string, down bool) error {
	if !down {
		return s.release(ctx)
	}
	code, ok := waylandPortalButton(button)
	if !ok {
		return inputNotSent(errors.New("unknown mouse button"))
	}
	return s.hold(ctx, InputPointer, "NotifyPointerButton", code)
}

func (s *waylandInput) Scroll(ctx context.Context, dx, dy int) error {
	sent := false
	for _, wheel := range waylandWheelSteps(dx, dy) {
		// One notch after the other: programs drop large jumps.
		step := int32(1)
		if wheel.steps < 0 {
			step = -1
		}
		for n := wheel.steps; n != 0; n -= step {
			if err := s.notify(ctx, InputPointer, "NotifyPointerAxisDiscrete", wheel.axis, step); err != nil {
				return partly(err, sent)
			}
			sent = true
			pause(ctx, 8*time.Millisecond)
		}
	}
	return nil
}

// partSent keeps the reason of a later refusal, but not that nothing was sent.
type partSent struct{ err error }

func (e partSent) Error() string { return "stopped after a part was sent: " + e.err.Error() }
func (e partSent) Is(target error) bool {
	return target != ErrInputNotSent && errors.Is(e.err, target)
}

func partly(err error, sent bool) error {
	if sent && errors.Is(err, ErrInputNotSent) {
		return partSent{err}
	}
	return err
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (s *waylandInput) Key(ctx context.Context, chord KeyChord) (err error) {
	sym, ok := x11Keysyms[chord.Key]
	if !ok {
		return inputNotSent(fmt.Errorf("%w: the key %q is not known here", ErrUnavailable, chord.Key))
	}
	if len(chord.Key) == 1 {
		if layout := keyboardLayout(ctx); !layout.latin {
			return inputNotSent(fmt.Errorf("%w: the keyboard layout in use (%s) has no key %q", ErrUnavailable, layout.name, chord.Key))
		}
	}
	sent := false
	pressed := 0
	defer func() {
		for ; pressed > 0; pressed-- {
			err = errors.Join(err, s.release(ctx))
		}
	}()
	press := func(code int32) error {
		if err := s.hold(ctx, InputKeyboard, "NotifyKeyboardKeysym", code); err != nil {
			if !errors.Is(err, ErrInputNotSent) {
				pressed++
			}
			return partly(err, sent)
		}
		pressed++
		sent = true
		return nil
	}
	for _, m := range x11ModifierKeysyms {
		if chord.Mods&m.bit != 0 {
			if err := press(int32(m.sym)); err != nil {
				return err
			}
		}
	}
	if err := press(int32(sym)); err != nil {
		return err
	}
	pause(ctx, 10*time.Millisecond)
	return nil
}

func (s *waylandInput) WithModifiers(ctx context.Context, mods Modifier, do func(context.Context) error) (err error) {
	pressed := 0
	defer func() {
		for ; pressed > 0; pressed-- {
			err = errors.Join(err, s.release(ctx))
		}
	}()
	for _, m := range x11ModifierKeysyms {
		if mods&m.bit == 0 {
			continue
		}
		if err := s.hold(ctx, InputKeyboard, "NotifyKeyboardKeysym", int32(m.sym)); err != nil {
			if !errors.Is(err, ErrInputNotSent) {
				pressed++
			}
			return partly(err, pressed > 0)
		}
		pressed++
	}
	return do(ctx)
}

const (
	// Mutter closes the connection of a program that cannot read its events
	// fast enough, and the program ends. So keys come at a pace that a slow one
	// follows, and long texts through the clipboard if the person allowed it.
	typingPause = 7 * time.Millisecond
	typingLimit = 300
)

// Type sends what the keyboard layout has as keys. Mutter drops every other
// character without an error, so such a text goes through the clipboard, if
// the person allowed that in the dialog.
func (s *waylandInput) Type(ctx context.Context, text string, paste KeyChord) (TypedText, error) {
	if text == "" {
		return TypedText{Way: "keys"}, nil
	}
	layout := keyboardLayout(ctx)
	if why := layout.missing(text); why != "" || s.grant.Clipboard && len(text) > typingLimit {
		if !s.grant.Clipboard {
			return TypedText{}, inputNotSent(fmt.Errorf("TEXT_NEEDS_CLIPBOARD: %s, and the person did not allow the clipboard in the dialog of GNOME", why))
		}
		lost, err := s.clip.paste(ctx, text, func(ctx context.Context) error { return s.Key(ctx, paste) })
		return TypedText{Way: "clipboard", ClipboardLost: lost}, err
	}
	for i, r := range text {
		sym := int32(keySymbol(r))
		if err := s.hold(ctx, InputKeyboard, "NotifyKeyboardKeysym", sym); err != nil {
			if !errors.Is(err, ErrInputNotSent) {
				_ = s.release(ctx)
			}
			return TypedText{Way: "keys"}, partly(err, i > 0)
		}
		if err := s.release(ctx); err != nil {
			return TypedText{Way: "keys"}, fmt.Errorf("the input could not be confirmed: %w", err)
		}
		pause(ctx, typingPause)
	}
	return TypedText{Way: "keys"}, nil
}

// waylandLayout is what the keyboard of the person can write now.
type waylandLayout struct {
	name  string
	latin bool // letters for shortcuts are where Dotway expects them
	ascii bool // every ASCII character is a key
	caps  bool
}

func (l waylandLayout) missing(text string) string {
	if l.caps {
		return "Caps Lock is on"
	}
	if !l.ascii {
		return "the keyboard layout in use (" + l.name + ") does not write plain keys"
	}
	for _, r := range text {
		if r != '\n' && r != '\t' && (r < 0x20 || r > 0x7e) {
			return fmt.Sprintf("the keyboard layout in use (%s) has no key for %q", l.name, r)
		}
	}
	return ""
}

var (
	layoutEntry = regexp.MustCompile(`\('([a-z]+)', '([^']+)'\)`)
	// Layouts with every ASCII character on the first three levels. Mutter
	// presses no more than Shift and AltGr.
	asciiLayouts = []string{"us", "gb", "au", "ca", "de", "at", "ch", "fr", "be", "es", "latam", "it", "pt", "br", "nl", "dk", "no", "se", "fi", "pl", "ie"}
	latinLayouts = append(slices.Clone(asciiLayouts), "vn", "cz", "sk", "hu", "ro", "hr", "si", "ee", "lv", "lt", "is", "tr")
)

// keyboardLayout reads the input source of the person. GNOME keeps the one in
// use first in its list. An input method (ibus) turns keys into other text.
var keyboardLayout = func(ctx context.Context) waylandLayout {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var failed error
	read := func(key string) [][]string {
		out, err := exec.CommandContext(ctx, gsettingsProgram, "get", "org.gnome.desktop.input-sources", key).Output()
		if err != nil {
			failed = err
			return nil
		}
		return layoutEntry.FindAllStringSubmatch(string(out), -1)
	}
	caps := capsLock()
	sources := read("sources")
	if len(sources) == 0 && failed == nil {
		// Nobody chose one: GNOME takes the one of the system, or us.
		layout, err := systemLayout(ctx)
		failed = err
		if err == nil {
			sources = [][]string{{"", "xkb", layout}}
		}
	}
	if len(sources) == 0 {
		return waylandLayout{name: fmt.Sprintf("unknown, %v", failed), caps: caps}
	}
	now := sources[0]
	for _, recent := range read("mru-sources") {
		if slices.ContainsFunc(sources, func(s []string) bool { return s[0] == recent[0] }) {
			now = recent
			break
		}
	}
	kind, name := now[1], now[2]
	country, _, _ := strings.Cut(name, "+")
	return waylandLayout{name: name, caps: caps,
		latin: kind == "xkb" && slices.Contains(latinLayouts, country) || kind == "ibus",
		ascii: kind == "xkb" && slices.Contains(asciiLayouts, country)}
}

func systemLayout(ctx context.Context) (string, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return "", err
	}
	defer conn.Close()
	var value dbus.Variant
	if err := conn.Object("org.freedesktop.locale1", "/org/freedesktop/locale1").
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, "org.freedesktop.locale1", "X11Layout").Store(&value); err != nil {
		return "", err
	}
	layout, _ := value.Value().(string)
	if layout, _, _ = strings.Cut(layout, ","); layout == "" {
		layout = "us"
	}
	return layout, nil
}

const gsettingsProgram = "/usr/bin/gsettings"

func capsLock() bool {
	lights, _ := filepath.Glob("/sys/class/leds/*::capslock/brightness")
	for _, light := range lights {
		if raw, err := os.ReadFile(light); err == nil && strings.TrimSpace(string(raw)) == "1" {
			return true
		}
	}
	return false
}

// PersonIdle asks Mutter, which counts every input device.
func (x11) PersonIdle(ctx context.Context) (time.Duration, error) {
	conn, err := dbus.SessionBus()
	if err != nil {
		return 0, fmt.Errorf("%w: Wayland session D-Bus is unavailable", ErrUnavailable)
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var ms uint64
	if err := conn.Object("org.gnome.Mutter.IdleMonitor", "/org/gnome/Mutter/IdleMonitor/Core").
		CallWithContext(ctx, "org.gnome.Mutter.IdleMonitor.GetIdletime", dbus.FlagNoAutoStart).Store(&ms); err != nil {
		return 0, fmt.Errorf("%w: this desktop does not tell when the person was active", ErrUnavailable)
	}
	return time.Duration(ms) * time.Millisecond, nil
}
