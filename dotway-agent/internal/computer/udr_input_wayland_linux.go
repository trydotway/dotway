//go:build linux && !android

package computer

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"dotway.dev/agent/internal/desktopruntime"
	"github.com/godbus/dbus/v5"
)

const (
	waylandRemoteKeyboard = uint32(1)
	waylandRemotePointer  = uint32(2)

	waylandButtonReleased = uint32(0)
	waylandButtonPressed  = uint32(1)

	waylandKeyReleased = uint32(0)
	waylandKeyPressed  = uint32(1)
)

type waylandRemoteDesktopGrant struct {
	conn *dbus.Conn

	session dbus.ObjectPath
	target  PortalCaptureTarget
	stream  uint32

	screenCastVersion    uint32
	remoteDesktopVersion uint32

	mu     sync.Mutex
	closed bool
}

func (g *waylandRemoteDesktopGrant) closeLocal() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

func (g *waylandRemoteDesktopGrant) Close(ctx context.Context) error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil
	}
	g.closed = true
	session, conn := g.session, g.conn
	g.mu.Unlock()

	var err error
	if conn != nil && session.IsValid() {
		err = conn.Object(portalDesktopName, session).
			CallWithContext(ctx, portalSessionIface+".Close", 0).Err
	}
	if conn != nil {
		_ = conn.Close()
	}
	return err
}

func (g *waylandRemoteDesktopGrant) ready() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.closed && g.conn != nil && g.session.IsValid() && g.stream != 0 &&
		g.target.ID != "" && g.target.Bounds.Width > 0 && g.target.Bounds.Height > 0
}

func waylandSessionFromResults(results map[string]dbus.Variant) (dbus.ObjectPath, error) {
	raw, ok := results["session_handle"]
	if !ok {
		return "", fmt.Errorf("%w: RemoteDesktop.CreateSession omitted session_handle", ErrUnavailable)
	}
	switch value := raw.Value().(type) {
	case string:
		path := dbus.ObjectPath(value)
		if path.IsValid() {
			return path, nil
		}
	case dbus.ObjectPath:
		if value.IsValid() {
			return value, nil
		}
	}
	return "", fmt.Errorf("%w: RemoteDesktop.CreateSession returned invalid session_handle", ErrUnavailable)
}

func openWaylandRemoteDesktopWith(ctx context.Context, conn *dbus.Conn, parentWindow string) (*waylandRemoteDesktopGrant, error) {
	if conn == nil {
		return nil, fmt.Errorf("%w: Wayland portal connection unavailable", ErrUnavailable)
	}
	client := newWaylandScreenCastClient(conn)
	screenVersion, err := portalInterfaceVersion(ctx, conn, portalScreenCastIface)
	if err != nil || screenVersion == 0 {
		return nil, fmt.Errorf("%w: xdg-desktop-portal ScreenCast is unavailable", ErrUnavailable)
	}
	remoteVersion, err := portalInterfaceVersion(ctx, conn, portalRemoteDesktopIface)
	if err != nil || remoteVersion == 0 {
		return nil, fmt.Errorf("%w: xdg-desktop-portal RemoteDesktop is unavailable", ErrUnavailable)
	}

	createToken, err := client.requestToken("dotway_rd_create_")
	if err != nil {
		return nil, err
	}
	sessionToken, err := client.requestToken("dotway_rd_session_")
	if err != nil {
		return nil, err
	}
	created, err := client.requestIface(ctx, portalRemoteDesktopIface, "CreateSession", map[string]dbus.Variant{
		"handle_token":         dbus.MakeVariant(createToken),
		"session_handle_token": dbus.MakeVariant(sessionToken),
	})
	if err != nil {
		return nil, err
	}
	session, err := waylandSessionFromResults(created)
	if err != nil {
		return nil, err
	}
	grant := &waylandRemoteDesktopGrant{
		conn: conn, session: session,
		screenCastVersion: screenVersion, remoteDesktopVersion: remoteVersion,
	}
	fail := func(cause error) (*waylandRemoteDesktopGrant, error) {
		closeCtx, cancel := context.WithTimeout(context.Background(), defaultPortalCleanupTimeout)
		defer cancel()
		_ = grant.Close(closeCtx)
		return nil, cause
	}

	selectSourceToken, err := client.requestToken("dotway_rd_source_")
	if err != nil {
		return fail(err)
	}
	sourceOptions := map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(selectSourceToken),
		"types":        dbus.MakeVariant(waylandSourceMonitor),
		"multiple":     dbus.MakeVariant(false),
	}
	if screenVersion >= 2 {
		sourceOptions["cursor_mode"] = dbus.MakeVariant(waylandCursorHidden)
	}
	if screenVersion >= 4 {
		sourceOptions["persist_mode"] = dbus.MakeVariant(uint32(0))
	}
	if _, err := client.requestIface(ctx, portalScreenCastIface, "SelectSources", session, sourceOptions); err != nil {
		return fail(err)
	}

	selectDeviceToken, err := client.requestToken("dotway_rd_devices_")
	if err != nil {
		return fail(err)
	}
	deviceOptions := map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(selectDeviceToken),
		"types":        dbus.MakeVariant(waylandRemoteKeyboard | waylandRemotePointer),
	}
	if remoteVersion >= 2 {
		deviceOptions["persist_mode"] = dbus.MakeVariant(uint32(0))
	}
	if _, err := client.requestIface(ctx, portalRemoteDesktopIface, "SelectDevices", session, deviceOptions); err != nil {
		return fail(err)
	}

	startToken, err := client.requestToken("dotway_rd_start_")
	if err != nil {
		return fail(err)
	}
	started, err := client.requestIface(ctx, portalRemoteDesktopIface, "Start", session, parentWindow, map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(startToken),
	})
	if err != nil {
		return fail(err)
	}
	streamsVariant, ok := started["streams"]
	if !ok {
		return fail(fmt.Errorf("%w: RemoteDesktop.Start omitted ScreenCast streams", ErrUnavailable))
	}
	streams, err := parseWaylandPortalStreams(streamsVariant.Value())
	if err != nil {
		return fail(fmt.Errorf("%w: RemoteDesktop.Start returned invalid streams: %v", ErrUnavailable, err))
	}
	target, err := waylandPortalTarget(streams)
	if err != nil {
		return fail(err)
	}
	if streams[0].NodeID == 0 {
		return fail(fmt.Errorf("%w: RemoteDesktop stream has no PipeWire node id for absolute mapping", ErrUnavailable))
	}
	grant.target = target
	grant.stream = streams[0].NodeID
	return grant, nil
}

const defaultPortalCleanupTimeout = 2 * time.Second

func OpenWaylandUDRInputBackend(ctx context.Context, parentWindow string) (desktopruntime.InputBackend, error) {
	if !waylandSession() {
		return nil, fmt.Errorf("%w: RemoteDesktop input is available only in a Wayland session", ErrUnavailable)
	}
	if os.Geteuid() == 0 {
		return nil, fmt.Errorf("%w: Wayland RemoteDesktop requires the active unprivileged desktop user", ErrUnavailable)
	}
	if protected, reason, known := linuxSessionProtection(ctx); known && protected {
		return nil, fmt.Errorf("%w: %w: %s", ErrUnavailable, ErrProtectedSurface, reason)
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("%w: Wayland session D-Bus is unavailable", ErrUnavailable)
	}
	grant, err := openWaylandRemoteDesktopWith(ctx, conn, parentWindow)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &waylandUDRInputBackend{grant: grant}, nil
}

type waylandUDRInputBackend struct {
	grant *waylandRemoteDesktopGrant
}

func (b *waylandUDRInputBackend) ID() string { return "wayland_remote_desktop_portal" }

func (b *waylandUDRInputBackend) Capabilities() desktopruntime.InputBackendCapabilities {
	ready := b != nil && b.grant != nil && b.grant.ready()
	return desktopruntime.InputBackendCapabilities{
		Move: ready, Click: ready, Scroll: ready, Drag: ready,
		KeyChord: ready, TypeText: ready,
		PhysicalConflictDetection: false,
		AbsolutePointer:           ready, ExactTargetFence: ready,
		UnicodeText: ready, IME: false, MaxTextBytes: 64 << 10,
	}
}

func (b *waylandUDRInputBackend) PhysicalState(context.Context, desktopruntime.Target) (desktopruntime.PhysicalInputState, error) {
	return desktopruntime.PhysicalInputState{Supported: false}, nil
}

func (b *waylandUDRInputBackend) call(ctx context.Context, method string, args ...any) error {
	if b == nil || b.grant == nil || !b.grant.ready() {
		return &desktopruntime.Error{Category: "INPUT_BLOCKED_BEFORE_SEND", Message: "Wayland RemoteDesktop grant is unavailable or revoked"}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b.grant.mu.Lock()
	conn, session := b.grant.conn, b.grant.session
	b.grant.mu.Unlock()
	callArgs := []any{session, map[string]dbus.Variant{}}
	callArgs = append(callArgs, args...)
	if err := conn.Object(portalDesktopName, portalDesktopPath).
		CallWithContext(ctx, portalRemoteDesktopIface+"."+method, 0, callArgs...).Err; err != nil {
		return &desktopruntime.Error{
			Category: "INPUT_OUTCOME_UNKNOWN",
			Message:  "Wayland RemoteDesktop portal dispatch could not be confirmed",
			Cause:    err,
		}
	}
	return nil
}

func (b *waylandUDRInputBackend) targetPoint(target desktopruntime.Target, p desktopruntime.InputPoint) (float64, float64, bool) {
	if b == nil || b.grant == nil {
		return 0, 0, false
	}
	g := b.grant.target.Bounds
	if target.Bounds.X != g.X || target.Bounds.Y != g.Y ||
		target.Bounds.Width != g.Width || target.Bounds.Height != g.Height {
		return 0, 0, false
	}
	if p.X < g.X || p.X >= g.X+g.Width || p.Y < g.Y || p.Y >= g.Y+g.Height {
		return 0, 0, false
	}
	return float64(p.X - g.X), float64(p.Y - g.Y), true
}

func (b *waylandUDRInputBackend) Move(ctx context.Context, target desktopruntime.Target, p desktopruntime.InputPoint) (desktopruntime.InputEffectResult, error) {
	x, y, ok := b.targetPoint(target, p)
	if !ok {
		return desktopruntime.InputEffectResult{}, &desktopruntime.Error{Category: "INPUT_BLOCKED_BEFORE_SEND", Message: "pointer target does not match the authorized Wayland stream"}
	}
	if err := b.call(ctx, "NotifyPointerMotionAbsolute", b.grant.stream, x, y); err != nil {
		return desktopruntime.InputEffectResult{MayHaveDispatched: categoryOfDesktopError(err) == "INPUT_OUTCOME_UNKNOWN"}, err
	}
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}

func waylandPortalButton(button string) (int32, bool) {
	switch button {
	case "left":
		return 0x110, true
	case "right":
		return 0x111, true
	case "middle":
		return 0x112, true
	default:
		return 0, false
	}
}

func (b *waylandUDRInputBackend) Button(ctx context.Context, target desktopruntime.Target, button string, down bool) (desktopruntime.InputEffectResult, error) {
	code, ok := waylandPortalButton(button)
	if !ok {
		return desktopruntime.InputEffectResult{}, &desktopruntime.Error{Category: "INPUT_BLOCKED_BEFORE_SEND", Message: "unsupported Wayland pointer button"}
	}
	state := waylandButtonReleased
	if down {
		state = waylandButtonPressed
	}
	if err := b.call(ctx, "NotifyPointerButton", code, state); err != nil {
		return desktopruntime.InputEffectResult{MayHaveDispatched: categoryOfDesktopError(err) == "INPUT_OUTCOME_UNKNOWN"}, err
	}
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}

func (b *waylandUDRInputBackend) Scroll(ctx context.Context, target desktopruntime.Target, dx, dy int) (desktopruntime.InputEffectResult, error) {
	dispatched := false
	for _, wheel := range waylandWheelSteps(dx, dy) {
		if err := b.call(ctx, "NotifyPointerAxisDiscrete", wheel.axis, wheel.steps); err != nil {
			return desktopruntime.InputEffectResult{MayHaveDispatched: dispatched || categoryOfDesktopError(err) == "INPUT_OUTCOME_UNKNOWN"}, err
		}
		dispatched = true
	}
	return desktopruntime.InputEffectResult{MayHaveDispatched: dispatched, Completed: true}, nil
}

type waylandWheel struct {
	axis  uint32 // 0 vertical, 1 horizontal
	steps int32
}

// waylandWheelSteps converts wheel notches of the portable contract (positive
// dy scrolls up, positive dx scrolls right) to portal steps, where positive
// vertical steps scroll down.
func waylandWheelSteps(dx, dy int) []waylandWheel {
	var out []waylandWheel
	if dy != 0 {
		out = append(out, waylandWheel{axis: 0, steps: int32(-dy)})
	}
	if dx != 0 {
		out = append(out, waylandWheel{axis: 1, steps: int32(dx)})
	}
	return out
}

func (b *waylandUDRInputBackend) Key(ctx context.Context, target desktopruntime.Target, key string, down bool) (desktopruntime.InputEffectResult, error) {
	sym, ok := x11LogicalKeysym(key)
	if !ok {
		return desktopruntime.InputEffectResult{}, &desktopruntime.Error{Category: "INPUT_BLOCKED_BEFORE_SEND", Message: "logical key is unavailable in the Wayland portal adapter"}
	}
	state := waylandKeyReleased
	if down {
		state = waylandKeyPressed
	}
	if err := b.call(ctx, "NotifyKeyboardKeysym", int32(sym), state); err != nil {
		return desktopruntime.InputEffectResult{MayHaveDispatched: categoryOfDesktopError(err) == "INPUT_OUTCOME_UNKNOWN"}, err
	}
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}

func (b *waylandUDRInputBackend) Text(ctx context.Context, target desktopruntime.Target, text string) (desktopruntime.InputEffectResult, error) {
	if text == "" {
		return desktopruntime.InputEffectResult{Completed: true}, nil
	}
	dispatched := false
	for _, r := range text {
		sym := keySymbol(r)
		if sym == 0 {
			if dispatched {
				return desktopruntime.InputEffectResult{MayHaveDispatched: true}, &desktopruntime.Error{Category: "INPUT_OUTCOME_UNKNOWN", Message: "Wayland text became unrepresentable after partial dispatch"}
			}
			return desktopruntime.InputEffectResult{}, &desktopruntime.Error{Category: "INPUT_BLOCKED_BEFORE_SEND", Message: "text is unavailable in the Wayland portal keysym path"}
		}
		if err := b.call(ctx, "NotifyKeyboardKeysym", int32(sym), waylandKeyPressed); err != nil {
			return desktopruntime.InputEffectResult{MayHaveDispatched: dispatched || categoryOfDesktopError(err) == "INPUT_OUTCOME_UNKNOWN"}, err
		}
		dispatched = true
		if err := b.call(ctx, "NotifyKeyboardKeysym", int32(sym), waylandKeyReleased); err != nil {
			return desktopruntime.InputEffectResult{MayHaveDispatched: true}, err
		}
	}
	return desktopruntime.InputEffectResult{MayHaveDispatched: dispatched, Completed: true}, nil
}

func categoryOfDesktopError(err error) string {
	if e, ok := err.(*desktopruntime.Error); ok {
		return e.Category
	}
	return ""
}

func (b *waylandUDRInputBackend) Close() error {
	if b == nil || b.grant == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), defaultPortalCleanupTimeout)
	defer cancel()
	return b.grant.Close(ctx)
}

var _ desktopruntime.InputBackend = (*waylandUDRInputBackend)(nil)
