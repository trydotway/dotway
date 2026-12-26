//go:build linux && !android

package computer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"image"
	"os"
	"reflect"
	"strconv"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	portalRequestIface = "org.freedesktop.portal.Request"
	portalSessionIface = "org.freedesktop.portal.Session"

	waylandSourceMonitor = uint32(1)
	waylandCursorHidden  = uint32(1)

	// Native Wayland routing stays fail-closed until T011-058/T011-060 record
	// a real compositor/portal/PipeWire qualification cohort.
	waylandCaptureQualified = false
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

func waylandPortalPair(value any) (int, int, bool) {
	rv := reflect.ValueOf(value)
	if !rv.IsValid() {
		return 0, 0, false
	}
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return 0, 0, false
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct && rv.Kind() != reflect.Array && rv.Kind() != reflect.Slice {
		return 0, 0, false
	}
	count := 0
	if rv.Kind() == reflect.Struct {
		count = rv.NumField()
	} else {
		count = rv.Len()
	}
	if count != 2 {
		return 0, 0, false
	}
	read := func(v reflect.Value) (int, bool) {
		switch v.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return int(v.Int()), true
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			u := v.Uint()
			if u > uint64(^uint(0)>>1) {
				return 0, false
			}
			return int(u), true
		default:
			return 0, false
		}
	}
	at := func(i int) reflect.Value {
		if rv.Kind() == reflect.Struct {
			return rv.Field(i)
		}
		return rv.Index(i)
	}
	x, ok := read(at(0))
	if !ok {
		return 0, 0, false
	}
	y, ok := read(at(1))
	return x, y, ok
}

func waylandPortalStreamID(stream waylandScreenCastStream) (string, error) {
	if raw, ok := stream.Properties["pipewire-serial"]; ok {
		switch serial := raw.Value().(type) {
		case uint64:
			if serial != 0 {
				return "pw:" + strconv.FormatUint(serial, 10), nil
			}
		case uint32:
			if serial != 0 {
				return "pw:" + strconv.FormatUint(uint64(serial), 10), nil
			}
		}
	}
	if raw, ok := stream.Properties["id"]; ok {
		if id, ok := raw.Value().(string); ok && id != "" {
			return "portal:" + id, nil
		}
	}
	if stream.NodeID != 0 {
		return "node:" + strconv.FormatUint(uint64(stream.NodeID), 10), nil
	}
	return "", fmt.Errorf("%w: portal ScreenCast stream has no usable target identity", ErrUnavailable)
}

func waylandPortalTarget(streams []waylandScreenCastStream) (PortalCaptureTarget, error) {
	if len(streams) != 1 {
		return PortalCaptureTarget{}, fmt.Errorf("%w: expected exactly one portal-granted monitor stream", ErrUnavailable)
	}
	stream := streams[0]
	if raw, ok := stream.Properties["source_type"]; ok {
		if source, ok := raw.Value().(uint32); !ok || source != waylandSourceMonitor {
			return PortalCaptureTarget{}, fmt.Errorf("%w: portal selected an unsupported ScreenCast source type", ErrUnavailable)
		}
	}
	sizeValue, ok := stream.Properties["size"]
	if !ok {
		return PortalCaptureTarget{}, fmt.Errorf("%w: portal ScreenCast stream omitted logical size", ErrUnavailable)
	}
	width, height, ok := waylandPortalPair(sizeValue.Value())
	if !ok || width <= 0 || height <= 0 || int64(width)*int64(height) > MaxCapturePixels {
		return PortalCaptureTarget{}, fmt.Errorf("%w: portal ScreenCast stream has invalid logical size", ErrUnavailable)
	}
	x, y := 0, 0
	if posValue, ok := stream.Properties["position"]; ok {
		if px, py, pairOK := waylandPortalPair(posValue.Value()); pairOK {
			x, y = px, py
		}
	}
	id, err := waylandPortalStreamID(stream)
	if err != nil {
		return PortalCaptureTarget{}, err
	}
	return PortalCaptureTarget{
		ID: id, Kind: "display", Bounds: Bounds{X: x, Y: y, Width: width, Height: height},
		SourceType: waylandSourceMonitor,
	}, nil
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

type waylandPortalCaptureGrant struct {
	conn   *dbus.Conn
	grant  *waylandScreenCastGrant
	source waylandPipeWireFrameSource
	target PortalCaptureTarget
	once   sync.Once
}

func (g *waylandPortalCaptureGrant) Target() PortalCaptureTarget {
	if g == nil {
		return PortalCaptureTarget{}
	}
	return g.target
}

func (g *waylandPortalCaptureGrant) Capture(ctx context.Context) (image.Image, error) {
	if g == nil || g.grant == nil || g.source == nil {
		return nil, fmt.Errorf("%w: Wayland portal capture grant unavailable", ErrUnavailable)
	}
	img, err := g.grant.Capture(ctx, g.source)
	if err != nil {
		return nil, err
	}
	if img == nil {
		return nil, fmt.Errorf("%w: Wayland portal returned no frame", ErrUnavailable)
	}
	bounds := img.Bounds()
	if bounds.Dx() != g.target.Bounds.Width || bounds.Dy() != g.target.Bounds.Height {
		if rgba, ok := img.(*image.RGBA); ok {
			clear(rgba.Pix)
		}
		return nil, fmt.Errorf("%w: Wayland stream pixel size differs from compositor logical size; mixed-scale cohort is not qualified", ErrUnavailable)
	}
	return img, nil
}

func (g *waylandPortalCaptureGrant) Close(ctx context.Context) error {
	if g == nil {
		return nil
	}
	var closeErr error
	g.once.Do(func() {
		if g.grant != nil {
			closeErr = g.grant.Close(ctx)
		}
		if g.conn != nil {
			_ = g.conn.Close()
		}
	})
	return closeErr
}

func openWaylandPortalCaptureWith(ctx context.Context, conn *dbus.Conn, source waylandPipeWireFrameSource) (PortalCaptureGrant, error) {
	if conn == nil || source == nil {
		return nil, fmt.Errorf("%w: Wayland ScreenCast capture dependency unavailable", ErrUnavailable)
	}
	client := newWaylandScreenCastClient(conn)
	grant, err := client.OpenMonitor(ctx, "")
	if err != nil {
		return nil, err
	}
	target, err := waylandPortalTarget(grant.Streams)
	if err != nil {
		_ = grant.Close(ctx)
		return nil, err
	}
	return &waylandPortalCaptureGrant{conn: conn, grant: grant, source: source, target: target}, nil
}

func (x11) OpenPortalCapture(ctx context.Context) (PortalCaptureGrant, error) {
	if !waylandSession() {
		return nil, fmt.Errorf("%w: portal capture is available only in a Wayland session", ErrUnavailable)
	}
	if !waylandCaptureQualified {
		return nil, fmt.Errorf("%w: Wayland ScreenCast/PipeWire implementation is not native-qualified on this cohort", ErrUnavailable)
	}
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
	version, err := portalInterfaceVersion(ctx, conn, portalScreenCastIface)
	if err != nil || version == 0 {
		_ = conn.Close()
		return nil, fmt.Errorf("%w: xdg-desktop-portal ScreenCast is unavailable", ErrUnavailable)
	}
	grant, err := openWaylandPortalCaptureWith(ctx, conn, newWaylandPipeWireFrameSource())
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return grant, nil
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
	return c.requestIface(ctx, portalScreenCastIface, method, args...)
}

func (c *waylandScreenCastClient) requestIface(
	ctx context.Context, iface, method string, args ...any,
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
		CallWithContext(ctx, iface+"."+method, 0, args...)
	if err := call.Store(&handle); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("%w: %s.%s: %v", ErrUnavailable, iface, method, err)
	}
	if !handle.IsValid() {
		return nil, fmt.Errorf("%w: %s.%s returned invalid request handle", ErrUnavailable, iface, method)
	}

	for {
		select {
		case <-ctx.Done():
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
				return nil, fmt.Errorf("%w: local user canceled %s.%s consent", ErrUnavailable, iface, method)
			default:
				return nil, fmt.Errorf("%w: %s.%s portal interaction ended with response %d", ErrUnavailable, iface, method, response)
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
	selectOptions := map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(selectToken),
		"types":        dbus.MakeVariant(waylandSourceMonitor),
		"multiple":     dbus.MakeVariant(false),
	}
	if version, versionErr := portalInterfaceVersion(ctx, c.conn, portalScreenCastIface); versionErr == nil {
		if version >= 2 {
			selectOptions["cursor_mode"] = dbus.MakeVariant(waylandCursorHidden)
		}
		if version >= 4 {
			// Explicitly opt out of restore tokens/persistent grants.
			selectOptions["persist_mode"] = dbus.MakeVariant(uint32(0))
		}
	}
	if _, err := c.request(ctx, "SelectSources", session, selectOptions); err != nil {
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
