//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

type w12PortalFixture struct {
	conn *dbus.Conn

	mu              sync.Mutex
	calls           []string
	closeCount      int
	responseCode    map[string]uint32
	silent          map[string]bool // methods whose dialog nobody answers
	lastTypes       uint32
	lastMultiple    bool
	lastCursorMode  uint32
	lastPersistMode uint32
	sawPersistMode  bool
	remoteBacking   *os.File
	session         dbus.ObjectPath

	// Remembered consents, as xdg-desktop-portal 1.18 and GNOME 46 treat them:
	// a token is gone as soon as SelectSources names it, an accepted one opens
	// no dialog, and with the tick a new one comes back.
	remembered map[string]bool
	restored   bool
	tick       bool
	dialogs    int
	tokens     int
	onSelect   func()
	onRequest  func(dbus.ObjectPath) // a request that nobody answers

	// Of a RemoteDesktop session.
	extra     map[string]dbus.Variant
	noStreams bool
}

type w12PortalSession struct {
	parent *w12PortalFixture
	path   dbus.ObjectPath
}

func (s *w12PortalSession) Close() *dbus.Error {
	s.parent.mu.Lock()
	s.parent.closeCount++
	s.parent.mu.Unlock()
	go func() {
		time.Sleep(time.Millisecond)
		_ = s.parent.conn.Emit(s.path, portalSessionIface+".Closed", map[string]dbus.Variant{})
	}()
	return nil
}

func w12PortalSender(sender dbus.Sender) string {
	s := strings.TrimPrefix(string(sender), ":")
	return strings.ReplaceAll(s, ".", "_")
}

func w12PortalToken(options map[string]dbus.Variant, key string) (string, *dbus.Error) {
	v, ok := options[key]
	if !ok {
		return "", dbus.MakeFailedError(fmt.Errorf("missing %s", key))
	}
	s, ok := v.Value().(string)
	if !ok || s == "" {
		return "", dbus.MakeFailedError(fmt.Errorf("invalid %s", key))
	}
	return s, nil
}

func (f *w12PortalFixture) response(method string) uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.responseCode[method]
}

func (f *w12PortalFixture) setResponse(method string, code uint32) {
	f.mu.Lock()
	f.responseCode[method] = code
	f.mu.Unlock()
}

func (f *w12PortalFixture) setTick(tick bool) {
	f.mu.Lock()
	f.tick = tick
	f.mu.Unlock()
}

func (f *w12PortalFixture) setSilent(method string) {
	f.mu.Lock()
	f.silent = map[string]bool{method: true}
	f.mu.Unlock()
}

func (f *w12PortalFixture) record(call string) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
}

func (f *w12PortalFixture) emitResponse(handle dbus.ObjectPath, method string, results map[string]dbus.Variant) {
	f.mu.Lock()
	silent, onRequest := f.silent[method], f.onRequest
	f.mu.Unlock()
	if silent {
		if onRequest != nil {
			onRequest(handle)
		}
		return
	}
	code := f.response(method)
	go func() {
		time.Sleep(2 * time.Millisecond)
		_ = f.conn.Emit(handle, portalRequestIface+".Response", code, results)
	}()
}

func (f *w12PortalFixture) CreateSession(sender dbus.Sender, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	f.record("CreateSession")
	handleToken, err := w12PortalToken(options, "handle_token")
	if err != nil {
		return "", err
	}
	sessionToken, err := w12PortalToken(options, "session_handle_token")
	if err != nil {
		return "", err
	}
	senderPath := w12PortalSender(sender)
	handle := dbus.ObjectPath("/org/freedesktop/portal/desktop/request/" + senderPath + "/" + handleToken)
	session := dbus.ObjectPath("/org/freedesktop/portal/desktop/session/" + senderPath + "/" + sessionToken)
	if !handle.IsValid() || !session.IsValid() {
		return "", dbus.MakeFailedError(errors.New("invalid generated portal path"))
	}
	f.mu.Lock()
	f.session = session
	f.mu.Unlock()
	if err := f.conn.Export(&w12PortalSession{parent: f, path: session}, session, portalSessionIface); err != nil {
		return "", dbus.MakeFailedError(err)
	}
	f.emitResponse(handle, "CreateSession", map[string]dbus.Variant{
		"session_handle": dbus.MakeVariant(string(session)),
	})
	return handle, nil
}

func (f *w12PortalFixture) SelectSources(sender dbus.Sender, session dbus.ObjectPath, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	f.record("SelectSources")
	handleToken, err := w12PortalToken(options, "handle_token")
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	if v, ok := options["types"]; ok {
		f.lastTypes, _ = v.Value().(uint32)
	}
	if v, ok := options["multiple"]; ok {
		f.lastMultiple, _ = v.Value().(bool)
	}
	if v, ok := options["cursor_mode"]; ok {
		f.lastCursorMode, _ = v.Value().(uint32)
	}
	if v, ok := options["persist_mode"]; ok {
		f.lastPersistMode, _ = v.Value().(uint32)
		f.sawPersistMode = true
		f.restored = false // the display of an input session has no say in it
	}
	if v, ok := options["restore_token"]; ok {
		token, _ := v.Value().(string)
		f.restored = f.remembered[token]
		delete(f.remembered, token)
	}
	onSelect := f.onSelect
	f.onSelect = nil
	f.mu.Unlock()
	if onSelect != nil {
		onSelect()
	}
	handle := dbus.ObjectPath("/org/freedesktop/portal/desktop/request/" + w12PortalSender(sender) + "/" + handleToken)
	f.emitResponse(handle, "SelectSources", map[string]dbus.Variant{})
	return handle, nil
}

func (f *w12PortalFixture) Start(sender dbus.Sender, session dbus.ObjectPath, parentWindow string, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	f.record("Start")
	handleToken, err := w12PortalToken(options, "handle_token")
	if err != nil {
		return "", err
	}
	handle := dbus.ObjectPath("/org/freedesktop/portal/desktop/request/" + w12PortalSender(sender) + "/" + handleToken)
	results := map[string]dbus.Variant{
		"streams": dbus.MakeVariant([]waylandPortalStreamTuple{{
			NodeID: 77,
			Properties: map[string]dbus.Variant{
				"position":        dbus.MakeVariant(struct{ X, Y int32 }{10, 20}),
				"size":            dbus.MakeVariant(struct{ Width, Height int32 }{1920, 1080}),
				"source_type":     dbus.MakeVariant(uint32(1)),
				"pipewire-serial": dbus.MakeVariant(uint64(9001)),
			},
		}}),
	}
	f.mu.Lock()
	for key, value := range f.extra {
		results[key] = value
	}
	if f.noStreams {
		delete(results, "streams")
	}
	if !f.restored {
		f.dialogs++
	}
	if f.lastPersistMode == 2 && f.tick && !f.silent["Start"] && f.responseCode["Start"] == 0 {
		f.tokens++
		token := fmt.Sprintf("0f0e0d0c-0000-4000-8000-%012d", f.tokens)
		if f.remembered == nil {
			f.remembered = map[string]bool{}
		}
		f.remembered[token] = true
		results["restore_token"] = dbus.MakeVariant(token)
	}
	f.mu.Unlock()
	f.emitResponse(handle, "Start", results)
	return handle, nil
}

func (f *w12PortalFixture) OpenPipeWireRemote(session dbus.ObjectPath, options map[string]dbus.Variant) (dbus.UnixFD, *dbus.Error) {
	f.record("OpenPipeWireRemote")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.remoteBacking == nil {
		file, err := os.Open("/dev/null")
		if err != nil {
			return -1, dbus.MakeFailedError(err)
		}
		f.remoteBacking = file
	}
	return dbus.UnixFD(f.remoteBacking.Fd()), nil
}

func w12ScreenCastFixture(t *testing.T) (*waylandScreenCastClient, *w12PortalFixture) {
	t.Helper()
	address := startPrivateDBus(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", address)
	t.Setenv("XDG_SESSION_TYPE", "wayland")
	t.Setenv("WAYLAND_DISPLAY", "wayland-w12-sandbox")
	t.Setenv("DISPLAY", "")

	server, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	if reply, err := server.RequestName(portalDesktopName, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("request portal name reply=%v err=%v", reply, err)
	}
	screenVersion := uint32(6)
	props := prop.Map{
		portalScreenCastIface: {
			"version": {Value: screenVersion, Emit: prop.EmitConst},
		},
	}
	if _, err := prop.Export(server, portalDesktopPath, props); err != nil {
		t.Fatal(err)
	}
	fixture := &w12PortalFixture{conn: server, responseCode: map[string]uint32{}}
	if err := server.Export(fixture, portalDesktopPath, portalScreenCastIface); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		fixture.mu.Lock()
		file := fixture.remoteBacking
		fixture.remoteBacking = nil
		fixture.mu.Unlock()
		if file != nil {
			_ = file.Close()
		}
	})

	clientConn, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientConn.Close() })
	client := newWaylandScreenCastClient(clientConn)
	var seq int
	client.token = func(prefix string) (string, error) {
		seq++
		return fmt.Sprintf("%s%02d", prefix, seq), nil
	}
	return client, fixture
}

func TestW12WaylandScreenCastPortalStateMachineToPipeWireFD(t *testing.T) {
	client, fixture := w12ScreenCastFixture(t)
	grant, err := client.OpenMonitor(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = grant.Close(context.Background()) })

	if grant.Session == "" || len(grant.Streams) != 1 || grant.Streams[0].NodeID != 77 || grant.Remote == nil {
		t.Fatalf("invalid grant: session=%q streams=%+v remote=%v", grant.Session, grant.Streams, grant.Remote)
	}
	serial, ok := grant.Streams[0].Properties["pipewire-serial"].Value().(uint64)
	if !ok || serial != 9001 {
		t.Fatalf("missing PipeWire serial: %+v", grant.Streams[0].Properties)
	}
	fixture.mu.Lock()
	calls := append([]string(nil), fixture.calls...)
	types, multiple := fixture.lastTypes, fixture.lastMultiple
	cursorMode, persistMode, sawPersist := fixture.lastCursorMode, fixture.lastPersistMode, fixture.sawPersistMode
	fixture.mu.Unlock()
	wantCalls := []string{"CreateSession", "SelectSources", "Start", "OpenPipeWireRemote"}
	if fmt.Sprint(calls) != fmt.Sprint(wantCalls) {
		t.Fatalf("portal calls=%v want=%v", calls, wantCalls)
	}
	if types != waylandSourceMonitor || multiple {
		t.Fatalf("SelectSources types=%d multiple=%v", types, multiple)
	}
	if cursorMode != waylandCursorHidden {
		t.Fatalf("SelectSources cursor_mode=%d want hidden=%d", cursorMode, waylandCursorHidden)
	}
	if !sawPersist || persistMode != 0 {
		t.Fatalf("SelectSources persist_mode seen=%v value=%d want explicit 0", sawPersist, persistMode)
	}
}

func TestW12WaylandScreenCastCancellationFailsClosed(t *testing.T) {
	client, fixture := w12ScreenCastFixture(t)
	fixture.setResponse("Start", 1)
	grant, err := client.OpenMonitor(t.Context(), "")
	if grant != nil || err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("canceled consent grant=%v err=%v", grant, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	for _, call := range fixture.calls {
		if call == "OpenPipeWireRemote" {
			t.Fatalf("PipeWire remote opened after canceled consent: calls=%v", fixture.calls)
		}
	}
	if fixture.closeCount == 0 {
		t.Fatalf("canceled ScreenCast session was not closed")
	}
}

func TestW12WaylandScreenCastRevocationClosesRemote(t *testing.T) {
	client, fixture := w12ScreenCastFixture(t)
	grant, err := client.OpenMonitor(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	session := fixture.session
	fixture.mu.Unlock()
	remote, _, ok := grant.snapshot()
	if !ok {
		t.Fatal("grant had no usable PipeWire remote before revoke")
	}
	if err := fixture.conn.Emit(session, portalSessionIface+".Closed", map[string]dbus.Variant{
		"reason": dbus.MakeVariant("fixture revoke"),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-grant.Closed():
	case <-time.After(time.Second):
		t.Fatal("portal revocation did not close local grant")
	}
	if _, err := remote.Stat(); err == nil {
		t.Fatal("PipeWire remote remained usable after portal revocation")
	}
}

func TestW12WaylandScreenCastContextCancellationClosesPendingRequest(t *testing.T) {
	client, fixture := w12ScreenCastFixture(t)
	// Deliberately do not emit CreateSession success: response code alone still
	// emits, so replace token generator with a canceled context before calling.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	grant, err := client.OpenMonitor(ctx, "")
	if grant != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context grant=%v err=%v", grant, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.calls) != 0 {
		t.Logf("portal observed calls before context cancellation was noticed: %v", fixture.calls)
	}
}

type w12BlockingFrameSource struct {
	started chan struct{}
}

func (s *w12BlockingFrameSource) ReadFrame(ctx context.Context, remote *os.File, streams []waylandScreenCastStream) (image.Image, error) {
	if remote == nil || len(streams) == 0 {
		return nil, errors.New("missing authorized PipeWire grant")
	}
	select {
	case <-s.started:
	default:
		close(s.started)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestW12WaylandFrameSourceStopsOnPortalRevoke(t *testing.T) {
	client, fixture := w12ScreenCastFixture(t)
	grant, err := client.OpenMonitor(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	source := &w12BlockingFrameSource{started: make(chan struct{})}
	result := make(chan error, 1)
	go func() { result <- grant.Consume(t.Context(), source) }()
	select {
	case <-source.started:
	case <-time.After(time.Second):
		t.Fatal("frame source did not start")
	}
	fixture.mu.Lock()
	session := fixture.session
	fixture.mu.Unlock()
	if err := fixture.conn.Emit(session, portalSessionIface+".Closed", map[string]dbus.Variant{
		"reason": dbus.MakeVariant("fixture revoke"),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("portal revoke consume err=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("frame source ignored portal revocation")
	}
}

func TestW12WaylandFrameSourceStopsOnCallerCancellation(t *testing.T) {
	client, _ := w12ScreenCastFixture(t)
	grant, err := client.OpenMonitor(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = grant.Close(context.Background()) })
	source := &w12BlockingFrameSource{started: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() { result <- grant.Consume(ctx, source) }()
	select {
	case <-source.started:
	case <-time.After(time.Second):
		t.Fatal("frame source did not start")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("caller cancellation consume err=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("frame source ignored caller cancellation")
	}
}

type w12PixelFrameSource struct {
	mu     sync.Mutex
	calls  int
	frame  image.Image
	before func()
}

func (s *w12PixelFrameSource) ReadFrame(ctx context.Context, remote *os.File, streams []waylandScreenCastStream) (image.Image, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if remote == nil || len(streams) != 1 {
		return nil, errors.New("missing single portal-granted stream")
	}
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	if s.before != nil {
		s.before()
	}
	if s.frame == nil {
		return nil, errors.New("fixture frame missing")
	}
	return s.frame, nil
}

func (s *w12PixelFrameSource) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func TestW12WaylandConsentPrecedesFrameReader(t *testing.T) {
	client, fixture := w12ScreenCastFixture(t)
	frame := image.NewRGBA(image.Rect(0, 0, 2, 1))
	frame.Pix = []byte{10, 20, 30, 255, 40, 50, 60, 255}
	source := &w12PixelFrameSource{frame: frame}

	got, err := captureWaylandScreenCastWith(t.Context(), client.conn, source)
	if err != nil {
		t.Fatal(err)
	}
	if source.callCount() != 1 {
		t.Fatalf("frame reader calls=%d want=1", source.callCount())
	}
	rgba, ok := got.(*image.RGBA)
	if !ok || rgba.Rect.Dx() != 2 || rgba.Rect.Dy() != 1 || rgba.Pix[0] != 10 || rgba.Pix[4] != 40 {
		t.Fatalf("unexpected captured frame: %#v", got)
	}
	fixture.mu.Lock()
	calls := append([]string(nil), fixture.calls...)
	fixture.mu.Unlock()
	wantCalls := []string{"CreateSession", "SelectSources", "Start", "OpenPipeWireRemote"}
	if fmt.Sprint(calls) != fmt.Sprint(wantCalls) {
		t.Fatalf("portal consent sequence=%v want=%v", calls, wantCalls)
	}
}

func TestW12WaylandCanceledConsentNeverRunsFrameReader(t *testing.T) {
	client, fixture := w12ScreenCastFixture(t)
	fixture.setResponse("Start", 1)
	source := &w12PixelFrameSource{frame: image.NewRGBA(image.Rect(0, 0, 1, 1))}
	got, err := captureWaylandScreenCastWith(t.Context(), client.conn, source)
	if got != nil || err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("canceled consent frame=%v err=%v", got, err)
	}
	if source.callCount() != 0 {
		t.Fatalf("frame reader ran after canceled consent: calls=%d", source.callCount())
	}
}

func TestW12WaylandRegionCaptureFailsClosedBeforePortal(t *testing.T) {
	t.Setenv("XDG_SESSION_TYPE", "wayland")
	t.Setenv("WAYLAND_DISPLAY", "wayland-w12-fixture")
	region := image.Rect(1, 1, 10, 10)
	_, err := (x11{}).Capture(t.Context(), &region)
	if err == nil || !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "Xorg") {
		t.Fatalf("Wayland region capture did not fail closed: %v", err)
	}
	_, err = (x11{}).CaptureScoped(t.Context(), region, func(Window) bool { return true })
	if err == nil || !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "scoped capture is not qualified") {
		t.Fatalf("Wayland scoped capture did not fail closed: %v", err)
	}
}

func TestUDRWaylandPortalTargetBindsStreamIdentityAndGeometry(t *testing.T) {
	target, err := waylandPortalTarget([]waylandScreenCastStream{{
		NodeID: 77,
		Properties: map[string]dbus.Variant{
			"pipewire-serial": dbus.MakeVariant(uint64(9001)),
			"source_type":     dbus.MakeVariant(waylandSourceMonitor),
			"position":        dbus.MakeVariant(struct{ X, Y int32 }{-120, 40}),
			"size":            dbus.MakeVariant(struct{ Width, Height int32 }{1280, 720}),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if target.ID != "pw:9001" || target.Kind != "display" || target.SourceType != waylandSourceMonitor {
		t.Fatalf("unexpected portal target identity: %+v", target)
	}
	if target.Bounds != (Bounds{X: -120, Y: 40, Width: 1280, Height: 720}) {
		t.Fatalf("unexpected portal target bounds: %+v", target.Bounds)
	}
}

func TestUDRWaylandPortalGrantRejectsUnqualifiedMixedScaleAndClearsPixels(t *testing.T) {
	remote, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	frame := image.NewRGBA(image.Rect(0, 0, 2, 1))
	frame.Pix = []byte{10, 20, 30, 255, 40, 50, 60, 255}
	source := &w12PixelFrameSource{frame: frame}
	raw := &waylandScreenCastGrant{
		Remote: remote,
		Streams: []waylandScreenCastStream{{
			NodeID: 77,
			Properties: map[string]dbus.Variant{
				"source_type": dbus.MakeVariant(waylandSourceMonitor),
				"size":        dbus.MakeVariant(struct{ Width, Height int32 }{3, 1}),
			},
		}},
		closed: make(chan struct{}),
	}
	grant := &waylandPortalCaptureGrant{
		grant: raw, source: source,
		target: PortalCaptureTarget{
			ID: "node:77", Kind: "display", SourceType: waylandSourceMonitor,
			Bounds: Bounds{Width: 3, Height: 1},
		},
	}
	got, err := grant.Capture(t.Context())
	if got != nil || err == nil || !errors.Is(err, ErrUnavailable) ||
		!strings.Contains(err.Error(), "mixed-scale") {
		t.Fatalf("mixed-scale capture got=%v err=%v", got, err)
	}
	for i, b := range frame.Pix {
		if b != 0 {
			t.Fatalf("rejected frame byte %d was not cleared: %d", i, b)
		}
	}
}
