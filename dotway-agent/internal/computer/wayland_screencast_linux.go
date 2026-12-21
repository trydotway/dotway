//go:build linux && !android

package computer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"image"
	"os"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	portalRequestIface = "org.freedesktop.portal.Request"
	portalSessionIface = "org.freedesktop.portal.Session"

	waylandSourceMonitor = uint32(1)
)

type waylandPortalStreamTuple struct {
	NodeID     uint32
	Properties map[string]dbus.Variant
}

type waylandScreenCastStream struct {
	NodeID     uint32
	Properties map[string]dbus.Variant
}

func parseWaylandPortalStreams(value any) ([]waylandScreenCastStream, error) {
	switch streams := value.(type) {
	case []waylandPortalStreamTuple:
		out := make([]waylandScreenCastStream, 0, len(streams))
		for _, stream := range streams {
			out = append(out, waylandScreenCastStream{NodeID: stream.NodeID, Properties: stream.Properties})
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("empty streams")
		}
		return out, nil
	case [][]interface{}:
		out := make([]waylandScreenCastStream, 0, len(streams))
		for i, tuple := range streams {
			if len(tuple) != 2 {
				return nil, fmt.Errorf("stream %d has %d fields", i, len(tuple))
			}
			nodeID, ok := tuple[0].(uint32)
			if !ok {
				return nil, fmt.Errorf("stream %d node id type %T", i, tuple[0])
			}
			properties, ok := tuple[1].(map[string]dbus.Variant)
			if !ok {
				return nil, fmt.Errorf("stream %d properties type %T", i, tuple[1])
			}
			out = append(out, waylandScreenCastStream{NodeID: nodeID, Properties: properties})
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("empty streams")
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported streams type %T", value)
	}
}

type waylandPipeWireFrameSource interface {
	// ReadFrame consumes an already-authorized PipeWire remote and stream
	// metadata and returns only pixels from that portal-granted stream.
	// Implementations must stop immediately when ctx is canceled or the
	// portal session is revoked.
	ReadFrame(ctx context.Context, remote *os.File, streams []waylandScreenCastStream) (image.Image, error)
}

func (g *waylandScreenCastGrant) Capture(ctx context.Context, source waylandPipeWireFrameSource) (image.Image, error) {
	remote, streams, ok := g.snapshot()
	if !ok {
		return nil, fmt.Errorf("%w: incomplete Wayland ScreenCast grant", ErrUnavailable)
	}
	if source == nil {
		return nil, fmt.Errorf("%w: PipeWire frame source unavailable", ErrUnavailable)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-runCtx.Done():
		case <-g.Closed():
			cancel()
		}
	}()
	frame, err := source.ReadFrame(runCtx, remote, streams)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	select {
	case <-g.Closed():
		return nil, fmt.Errorf("%w: Wayland ScreenCast session revoked", ErrUnavailable)
	default:
	}
	return frame, err
}

func (g *waylandScreenCastGrant) Consume(ctx context.Context, source waylandPipeWireFrameSource) error {
	_, err := g.Capture(ctx, source)
	return err
}

type waylandScreenCastGrant struct {
	conn    *dbus.Conn
	Session dbus.ObjectPath
	Streams []waylandScreenCastStream
	Remote  *os.File

	mu        sync.Mutex
	released  bool
	closed    chan struct{}
	stopWatch context.CancelFunc
	closeOnce sync.Once
}

func (g *waylandScreenCastGrant) Closed() <-chan struct{} {
	if g == nil || g.closed == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return g.closed
}

func (g *waylandScreenCastGrant) closeLocal() {
	if g == nil {
		return
	}
	g.closeOnce.Do(func() {
		g.mu.Lock()
		g.released = true
		remote := g.Remote
		g.Remote = nil
		stopWatch := g.stopWatch
		g.mu.Unlock()
		if stopWatch != nil {
			stopWatch()
		}
		if remote != nil {
			_ = remote.Close()
		}
		if g.closed != nil {
			close(g.closed)
		}
	})
}

func (g *waylandScreenCastGrant) setStreams(streams []waylandScreenCastStream) bool {
	if g == nil || len(streams) == 0 {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.released {
		return false
	}
	g.Streams = append([]waylandScreenCastStream(nil), streams...)
	return true
}

func (g *waylandScreenCastGrant) setRemote(remote *os.File) bool {
	if g == nil || remote == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.released {
		return false
	}
	g.Remote = remote
	return true
}

func (g *waylandScreenCastGrant) snapshot() (*os.File, []waylandScreenCastStream, bool) {
	if g == nil {
		return nil, nil, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.released || g.Remote == nil || len(g.Streams) == 0 {
		return nil, nil, false
	}
	return g.Remote, append([]waylandScreenCastStream(nil), g.Streams...), true
}

func (g *waylandScreenCastGrant) Close(ctx context.Context) error {
	if g == nil {
		return nil
	}
	var err error
	if g.conn != nil && g.Session.IsValid() {
		err = g.conn.Object(portalDesktopName, g.Session).
			CallWithContext(ctx, portalSessionIface+".Close", 0).Err
	}
	g.closeLocal()
	return err
}

type waylandScreenCastClient struct {
	conn  *dbus.Conn
	token func(string) (string, error)
}

func newWaylandScreenCastClient(conn *dbus.Conn) *waylandScreenCastClient {
	return &waylandScreenCastClient{conn: conn, token: randomPortalToken}
}

func captureWaylandScreenCastWith(ctx context.Context, conn *dbus.Conn, source waylandPipeWireFrameSource) (image.Image, error) {
	if conn == nil || source == nil {
		return nil, fmt.Errorf("%w: Wayland ScreenCast capture dependency unavailable", ErrUnavailable)
	}
	client := newWaylandScreenCastClient(conn)
	grant, err := client.OpenMonitor(ctx, "")
	if err != nil {
		return nil, err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = grant.Close(closeCtx)
	}()
	return grant.Capture(ctx, source)
}

func captureWaylandScreenCast(ctx context.Context) (image.Image, error) {
	if !waylandPipeWireAvailable() {
		return nil, fmt.Errorf("%w: Wayland PipeWire frame reader is not included in this build", ErrUnavailable)
	}
	if os.Geteuid() == 0 {
		return nil, fmt.Errorf("%w: Wayland ScreenCast requires the active unprivileged desktop user", ErrUnavailable)
	}
	if protected, reason, known := linuxSessionProtection(ctx); known && protected {
		if reason == "" {
			reason = "Linux graphical session is locked or inactive"
		}
		return nil, fmt.Errorf("%w: %w: %s", ErrUnavailable, ErrProtectedSurface, reason)
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("%w: Wayland session D-Bus is unavailable", ErrUnavailable)
	}
	defer conn.Close()
	version, err := portalInterfaceVersion(ctx, conn, portalScreenCastIface)
	if err != nil || version == 0 {
		return nil, fmt.Errorf("%w: xdg-desktop-portal ScreenCast is unavailable", ErrUnavailable)
	}
	return captureWaylandScreenCastWith(ctx, conn, newWaylandPipeWireFrameSource())
}

func randomPortalToken(prefix string) (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(raw[:]), nil
}

func (c *waylandScreenCastClient) requestToken(prefix string) (string, error) {
	if c == nil || c.token == nil {
		return "", fmt.Errorf("%w: portal token generator unavailable", ErrUnavailable)
	}
	token, err := c.token(prefix)
	if err != nil || token == "" {
		if err == nil {
			err = fmt.Errorf("empty portal token")
		}
		return "", fmt.Errorf("%w: generate portal request token: %v", ErrUnavailable, err)
	}
	return token, nil
}

func (c *waylandScreenCastClient) request(
	ctx context.Context, method string, args ...any,
) (map[string]dbus.Variant, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("%w: Wayland portal connection unavailable", ErrUnavailable)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	signals := make(chan *dbus.Signal, 8)
	c.conn.Signal(signals)
	defer c.conn.RemoveSignal(signals)
	match := []dbus.MatchOption{
		dbus.WithMatchInterface(portalRequestIface),
		dbus.WithMatchMember("Response"),
	}
	if err := c.conn.AddMatchSignalContext(ctx, match...); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("%w: subscribe portal response: %v", ErrUnavailable, err)
	}
	defer func() { _ = c.conn.RemoveMatchSignal(match...) }()

	var handle dbus.ObjectPath
	call := c.conn.Object(portalDesktopName, portalDesktopPath).
		CallWithContext(ctx, portalScreenCastIface+"."+method, 0, args...)
	if err := call.Store(&handle); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("%w: ScreenCast.%s: %v", ErrUnavailable, method, err)
	}
	if !handle.IsValid() {
		return nil, fmt.Errorf("%w: ScreenCast.%s returned invalid request handle", ErrUnavailable, method)
	}

	for {
		select {
		case <-ctx.Done():
			// Abort any portal UI/request still pending. Ignore Close errors;
			// the caller receives the original cancellation reason.
			_ = c.conn.Object(portalDesktopName, handle).
				Call(portalRequestIface+".Close", dbus.FlagNoReplyExpected).Err
			return nil, ctx.Err()
		case signal, ok := <-signals:
			if !ok {
				return nil, fmt.Errorf("%w: portal response channel closed", ErrUnavailable)
			}
			if signal == nil || signal.Path != handle ||
				signal.Name != portalRequestIface+".Response" || len(signal.Body) != 2 {
				continue
			}
			response, ok := signal.Body[0].(uint32)
			if !ok {
				return nil, fmt.Errorf("%w: invalid portal response code", ErrUnavailable)
			}
			results, ok := signal.Body[1].(map[string]dbus.Variant)
			if !ok {
				return nil, fmt.Errorf("%w: invalid portal response results", ErrUnavailable)
			}
			switch response {
			case 0:
				return results, nil
			case 1:
				return nil, fmt.Errorf("%w: local user canceled ScreenCast.%s consent", ErrUnavailable, method)
			default:
				return nil, fmt.Errorf("%w: ScreenCast.%s portal interaction ended with response %d", ErrUnavailable, method, response)
			}
		}
	}
}

func (c *waylandScreenCastClient) OpenMonitor(ctx context.Context, parentWindow string) (*waylandScreenCastGrant, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("%w: Wayland portal connection unavailable", ErrUnavailable)
	}
	createToken, err := c.requestToken("dotway_sc_create_")
	if err != nil {
		return nil, err
	}
	sessionToken, err := c.requestToken("dotway_sc_session_")
	if err != nil {
		return nil, err
	}
	createResults, err := c.request(ctx, "CreateSession", map[string]dbus.Variant{
		"handle_token":         dbus.MakeVariant(createToken),
		"session_handle_token": dbus.MakeVariant(sessionToken),
	})
	if err != nil {
		return nil, err
	}
	rawSession, ok := createResults["session_handle"]
	if !ok {
		return nil, fmt.Errorf("%w: ScreenCast.CreateSession omitted session_handle", ErrUnavailable)
	}
	sessionString, ok := rawSession.Value().(string)
	if !ok {
		return nil, fmt.Errorf("%w: ScreenCast.CreateSession returned invalid session_handle type", ErrUnavailable)
	}
	session := dbus.ObjectPath(sessionString)
	if !session.IsValid() {
		return nil, fmt.Errorf("%w: ScreenCast.CreateSession returned invalid session path", ErrUnavailable)
	}

	grant := &waylandScreenCastGrant{
		conn: c.conn, Session: session, closed: make(chan struct{}),
	}
	if err := grant.watchRevocation(); err != nil {
		grant.closeLocal()
		return nil, err
	}
	fail := func(err error) (*waylandScreenCastGrant, error) {
		// Reuse the caller context so an already-canceled request cannot block
		// on portal cleanup. Close always performs the local FD/session fence.
		_ = grant.Close(ctx)
		return nil, err
	}

	selectToken, err := c.requestToken("dotway_sc_select_")
	if err != nil {
		return fail(err)
	}
	if _, err := c.request(ctx, "SelectSources", session, map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(selectToken),
		"types":        dbus.MakeVariant(waylandSourceMonitor),
		"multiple":     dbus.MakeVariant(false),
	}); err != nil {
		return fail(err)
	}

	startToken, err := c.requestToken("dotway_sc_start_")
	if err != nil {
		return fail(err)
	}
	startResults, err := c.request(ctx, "Start", session, parentWindow, map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(startToken),
	})
	if err != nil {
		return fail(err)
	}
	streamsVariant, ok := startResults["streams"]
	if !ok {
		return fail(fmt.Errorf("%w: ScreenCast.Start omitted streams", ErrUnavailable))
	}
	streams, err := parseWaylandPortalStreams(streamsVariant.Value())
	if err != nil {
		return fail(fmt.Errorf("%w: ScreenCast.Start returned invalid streams: %v", ErrUnavailable, err))
	}
	if !grant.setStreams(streams) {
		return fail(fmt.Errorf("%w: Wayland ScreenCast session was revoked before stream use", ErrUnavailable))
	}

	var remoteFD dbus.UnixFD
	call := c.conn.Object(portalDesktopName, portalDesktopPath).
		CallWithContext(ctx, portalScreenCastIface+".OpenPipeWireRemote", 0, session, map[string]dbus.Variant{})
	if err := call.Store(&remoteFD); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fail(ctxErr)
		}
		return fail(fmt.Errorf("%w: ScreenCast.OpenPipeWireRemote: %v", ErrUnavailable, err))
	}
	if int32(remoteFD) < 0 {
		return fail(fmt.Errorf("%w: ScreenCast.OpenPipeWireRemote returned invalid fd", ErrUnavailable))
	}
	remote := os.NewFile(uintptr(remoteFD), "dotway-wayland-pipewire")
	if remote == nil {
		return fail(fmt.Errorf("%w: could not own PipeWire remote fd", ErrUnavailable))
	}
	if !grant.setRemote(remote) {
		_ = remote.Close()
		return fail(fmt.Errorf("%w: Wayland ScreenCast session was revoked before PipeWire use", ErrUnavailable))
	}
	return grant, nil
}

func (g *waylandScreenCastGrant) watchRevocation() error {
	if g == nil || g.conn == nil || !g.Session.IsValid() {
		return fmt.Errorf("%w: invalid Wayland ScreenCast session", ErrUnavailable)
	}
	ctx, cancel := context.WithCancel(context.Background())
	g.mu.Lock()
	if g.released {
		g.mu.Unlock()
		cancel()
		return fmt.Errorf("%w: Wayland ScreenCast session already revoked", ErrUnavailable)
	}
	g.stopWatch = cancel
	g.mu.Unlock()
	signals := make(chan *dbus.Signal, 4)
	g.conn.Signal(signals)
	match := []dbus.MatchOption{
		dbus.WithMatchObjectPath(g.Session),
		dbus.WithMatchInterface(portalSessionIface),
		dbus.WithMatchMember("Closed"),
	}
	if err := g.conn.AddMatchSignal(match...); err != nil {
		g.conn.RemoveSignal(signals)
		cancel()
		return fmt.Errorf("%w: subscribe ScreenCast session close: %v", ErrUnavailable, err)
	}
	go func() {
		defer g.conn.RemoveSignal(signals)
		defer func() { _ = g.conn.RemoveMatchSignal(match...) }()
		for {
			select {
			case <-ctx.Done():
				return
			case signal, ok := <-signals:
				if !ok {
					g.closeLocal()
					return
				}
				if signal != nil && signal.Path == g.Session && signal.Name == portalSessionIface+".Closed" {
					g.closeLocal()
					return
				}
			}
		}
	}()
	return nil
}
