//go:build linux && !android

package computer

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

type x11 struct{}

func New() Backend { return x11{} }

func (d x11) CheckCaptureSession(ctx context.Context) error {
	return d.checkCaptureSession(ctx, linuxSessionProtection)
}

func (d x11) checkCaptureSession(ctx context.Context, protection func(context.Context) (bool, string, bool)) error {
	if protection != nil {
		if protected, reason, known := protection(ctx); known && protected {
			if reason == "" {
				reason = "Linux graphical session is locked or inactive"
			}
			return fmt.Errorf("%w: %w: %s", ErrUnavailable, ErrProtectedSurface, reason)
		}
	}
	if waylandSession() {
		if waylandQuestion(ctx) || waylandInputRoute(ctx) || waylandShareRoute(ctx) {
			return waylandUnlocked(ctx)
		}
		status := d.ConsentStatus(ctx)
		if status.Reason == "" {
			status.Reason = "Wayland Computer Use requires a consent-aware portal session"
		}
		if status.State == "consent_required" {
			return fmt.Errorf("%w: %w: %s", ErrUnavailable, ErrConsentRequired, status.Reason)
		}
		return fmt.Errorf("%w: %s", ErrUnavailable, status.Reason)
	}
	x, err := openX(ctx)
	if err == nil {
		x.close()
	}
	return err
}

type xClient struct {
	conn  *xgb.Conn
	wire  net.Conn
	stop  func() bool
	root  xproto.Window
	setup *xproto.SetupInfo
}

func localDisplay(display string) (number string, screen int, err error) {
	number, local := strings.CutPrefix(display, ":")
	if !local {
		return "", 0, ErrUnavailable
	}
	number, screenText, hasScreen := strings.Cut(number, ".")
	id, err := strconv.ParseUint(number, 10, 16)
	if err != nil || strconv.FormatUint(id, 10) != number {
		return "", 0, ErrUnavailable
	}
	if hasScreen {
		screenID, err := strconv.ParseUint(screenText, 10, 8)
		if err != nil {
			return "", 0, ErrUnavailable
		}
		screen = int(screenID)
	}
	return number, screen, nil
}

// xAuthority reads only MIT-MAGIC-COOKIE-1 records for this local host/display.
// xgb.NewConnDisplay can retry without an authority cookie.
func xAuthority(path, host, display string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", ErrUnavailable
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 || info.Mode().Perm()&0077 != 0 {
		return "", ErrUnavailable
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Uid != uint32(os.Geteuid()) {
		return "", ErrUnavailable
	}
	reader := io.LimitReader(f, 1<<20)
	var family uint16
	for binary.Read(reader, binary.BigEndian, &family) == nil {
		var fields [4]string
		for i := range fields {
			var size uint16
			if err := binary.Read(reader, binary.BigEndian, &size); err != nil {
				return "", ErrUnavailable
			}
			raw := make([]byte, size)
			if _, err := io.ReadFull(reader, raw); err != nil {
				return "", ErrUnavailable
			}
			fields[i] = string(raw)
		}
		if family == 256 && fields[0] == host && (fields[1] == display || fields[1] == "") &&
			fields[2] == "MIT-MAGIC-COOKIE-1" && len(fields[3]) == 16 {
			return hex.EncodeToString([]byte(fields[3])), nil
		}
	}
	return "", ErrUnavailable
}

func openX(ctx context.Context) (*xClient, error) {
	if waylandSession() {
		status := (x11{}).ConsentStatus(ctx)
		if status.Reason == "" {
			status.Reason = "Wayland requires a consent-aware adapter"
		}
		if status.State == "consent_required" {
			return nil, fmt.Errorf("%w: %w: %s", ErrUnavailable, ErrConsentRequired, status.Reason)
		}
		return nil, fmt.Errorf("%w: %s", ErrUnavailable, status.Reason)
	}
	return dialX(ctx)
}

// dialX connects to the X server of this session. In a Wayland session that is
// Xwayland: good for a window of Dotway, and for nothing that belongs to other
// programs. Pictures and input go through openX, which refuses there.
func dialX(ctx context.Context) (*xClient, error) {
	if os.Geteuid() == 0 {
		return nil, fmt.Errorf("%w: X11 requires an unprivileged desktop user", ErrUnavailable)
	}
	rawDisplay := os.Getenv("DISPLAY")
	if rawDisplay == "" {
		return nil, fmt.Errorf("%w: no local X11 DISPLAY is configured", ErrUnavailable)
	}
	display, screen, err := localDisplay(rawDisplay)
	if err != nil {
		return nil, fmt.Errorf("%w: DISPLAY does not select a local X11 socket", ErrUnavailable)
	}
	authPath := os.Getenv("XAUTHORITY")
	if authPath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, ErrUnavailable
		}
		authPath = filepath.Join(home, ".Xauthority")
	}
	host, err := os.Hostname()
	if err != nil {
		return nil, ErrUnavailable
	}
	cookie, err := xAuthority(authPath, host, display)
	if err != nil {
		return nil, fmt.Errorf("%w: local X11 authorization required", ErrUnavailable)
	}

	dialer := net.Dialer{Timeout: 3 * time.Second}
	wire, err := dialer.DialContext(ctx, "unix", "/tmp/.X11-unix/X"+display)
	if err != nil {
		return nil, fmt.Errorf("%w: local X11 server is unreachable", ErrUnavailable)
	}
	wire.SetDeadline(time.Now().Add(15 * time.Second))
	stop := context.AfterFunc(ctx, func() { wire.SetDeadline(time.Now()) })
	conn, err := xgb.NewConnNetWithCookieHex(wire, cookie)
	if err != nil {
		stop()
		wire.Close()
		return nil, fmt.Errorf("%w: local X11 handshake failed", ErrUnavailable)
	}
	x := &xClient{conn: conn, wire: wire, stop: stop, setup: xproto.Setup(conn)}
	if screen >= len(x.setup.Roots) {
		x.close()
		return nil, ErrUnavailable
	}
	x.root = x.setup.Roots[screen].Root
	return x, nil
}

func (x *xClient) close() {
	x.stop()
	x.wire.SetDeadline(time.Now().Add(time.Second))
	x.conn.Close()
	for {
		event, err := x.conn.WaitForEvent()
		if event == nil && err == nil {
			break
		}
	}
	x.wire.Close()
}

func (x *xClient) geometry(drawable xproto.Drawable) (image.Rectangle, error) {
	r, err := xproto.GetGeometry(x.conn, drawable).Reply()
	if err != nil {
		return image.Rectangle{}, err
	}
	return image.Rect(0, 0, int(r.Width), int(r.Height)), nil
}

func (x *xClient) atom(name string, onlyIfExists bool) (xproto.Atom, error) {
	r, err := xproto.InternAtom(x.conn, onlyIfExists, uint16(len(name)), name).Reply()
	if err != nil {
		return 0, err
	}
	return r.Atom, nil
}

func (x *xClient) property(window xproto.Window, name string, typ xproto.Atom, words uint32) ([]byte, error) {
	atom, err := x.atom(name, true)
	if err != nil || atom == 0 {
		return nil, err
	}
	reply, err := xproto.GetProperty(x.conn, false, window, atom, typ, 0, words).Reply()
	if err != nil {
		return nil, err
	}
	if reply.Type == 0 || (typ != xproto.AtomAny && reply.Type != typ) {
		return nil, nil
	}
	return reply.Value, nil
}

func (x11) ActiveWindow(ctx context.Context) (Window, error) {
	x, err := openX(ctx)
	if err != nil {
		return Window{}, err
	}
	defer x.close()
	window, err := x.activeWindowID()
	if err != nil {
		return Window{}, err
	}
	if window <= 1 || window == x.root {
		return Window{}, fmt.Errorf("%w: no active desktop window", ErrWindowChanging)
	}
	w, err := x.describeWindow(window)
	if err != nil && x11WindowVanished(err) {
		// _NET_ACTIVE_WINDOW can still name a window the client just
		// destroyed until the window manager focuses its successor.
		return Window{}, fmt.Errorf("%w: %v", ErrWindowChanging, err)
	}
	return w, err
}

// x11WindowVanished reports protocol errors raised for a window that no
// longer exists.
func x11WindowVanished(err error) bool {
	var badWindow xproto.WindowError
	var badDrawable xproto.DrawableError
	return errors.As(err, &badWindow) || errors.As(err, &badDrawable)
}

func (x *xClient) describeWindow(window xproto.Window) (Window, error) {
	if window <= 1 || window == x.root {
		return Window{}, ErrUncontrollableWindow
	}
	bounds, err := x.geometry(xproto.Drawable(window))
	if err != nil {
		return Window{}, err
	}
	coords, err := xproto.TranslateCoordinates(x.conn, window, x.root, 0, 0).Reply()
	if err != nil {
		return Window{}, err
	}
	utf8Atom, err := x.atom("UTF8_STRING", true)
	if err != nil {
		return Window{}, err
	}
	var title []byte
	if utf8Atom != 0 {
		title, err = x.property(window, "_NET_WM_NAME", utf8Atom, 1024)
		if err != nil {
			return Window{}, err
		}
	}
	if len(title) == 0 {
		title, err = x.property(window, "WM_NAME", xproto.AtomString, 1024)
		if err != nil {
			return Window{}, err
		}
		title = []byte(latin1(title))
	}
	bounds = bounds.Add(image.Pt(int(coords.DstX), int(coords.DstY)))
	result := Window{Bounds: BoundsOf(bounds), Title: strings.ToValidUTF8(string(title), "\uFFFD"), WindowID: x11WindowID(window)}
	x.observeX11Owner(window, &result)
	return result, nil
}

func latin1(value []byte) string {
	runes := make([]rune, len(value))
	for i, b := range value {
		runes[i] = rune(b)
	}
	return string(runes)
}
