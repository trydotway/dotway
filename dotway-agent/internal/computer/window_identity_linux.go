//go:build linux && !android

package computer

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/res"
	"github.com/jezek/xgb/xproto"
)

const maxX11TransientDepth = 8

func x11WindowID(window xproto.Window) string {
	return windowIdentity("x11", os.Getenv("DISPLAY"), strconv.FormatUint(uint64(window), 10))
}

// Observe identity without granting scoped capture, activation or input.
// _NET_WM_PID and WM_TRANSIENT_FOR are client-supplied hints. Confirm the
// resource owner's PID through the local X server before using either.
func (x *xClient) observeX11Owner(window xproto.Window, result *Window) {
	if err := res.Init(x.conn); err != nil {
		return
	}
	version, err := res.QueryVersion(x.conn, 1, 2).Reply()
	if err != nil || version == nil || version.ServerMajor < 1 ||
		(version.ServerMajor == 1 && version.ServerMinor < 2) {
		return
	}
	pid := x.x11OwnerPID(window)
	if pid == 0 {
		return
	}
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	info, err := os.Stat(proc)
	if err != nil {
		return
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	result.Elevated = owner.Uid == 0
	if owner.Uid != uint32(os.Geteuid()) {
		return
	}
	executable, err := os.Readlink(filepath.Join(proc, "exe"))
	if err != nil || !filepath.IsAbs(executable) || strings.HasSuffix(executable, " (deleted)") {
		return
	}
	rootOwner := x.x11RootOwner(window, pid)
	// Confirm the original resource is still associated with this client
	// after reading Linux process information and following transient links.
	if x.x11OwnerPID(window) != pid {
		return
	}
	result.PID = pid
	result.ProcessName = filepath.Base(executable)
	result.ScopeID = ScopeIdentity("x11", filepath.Clean(executable))
	if rootOwner != 0 {
		result.RootOwnerID = x11WindowID(rootOwner)
		result.Controllable = !result.Elevated && x11ControllableProcess(result.ProcessName)
	}
}

func x11ControllableProcess(name string) bool {
	if passwordManager(name) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "dotway", "dotway-agent", "dotway-desktop", "gnome-shell", "gnome-session-binary", "mutter-x11-frames",
		"plasmashell", "kwin_x11", "xfwm4", "openbox", "i3", "xorg", "xwayland", "gdm-x-session":
		return false
	default:
		return true
	}
}

func (x *xClient) x11OwnerPID(window xproto.Window) int {
	if window <= 1 || window == x.root {
		return 0
	}
	const pidMask = res.ClientIdMaskLocalClientPID
	reply, err := res.QueryClientIds(x.conn, 1, []res.ClientIdSpec{{Client: uint32(window), Mask: pidMask}}).Reply()
	if err != nil || reply == nil || len(reply.Ids) != 1 {
		return 0
	}
	id := reply.Ids[0]
	if id.Spec.Mask != pidMask || id.Length != 4 || len(id.Value) != 1 ||
		id.Value[0] == 0 || id.Value[0] > math.MaxInt32 {
		return 0
	}
	pid := id.Value[0]
	pidAtom, err := x.atom("_NET_WM_PID", true)
	if err != nil {
		return 0
	}
	claimed, present, err := x.x11Word(window, pidAtom, xproto.AtomCardinal)
	if err != nil || (present && claimed != pid) {
		return 0
	}
	return int(pid)
}

func (x *xClient) x11RootOwner(window xproto.Window, pid int) xproto.Window {
	seen := make(map[xproto.Window]bool, maxX11TransientDepth)
	for depth := 0; depth < maxX11TransientDepth; depth++ {
		seen[window] = true
		value, present, err := x.x11Word(window, xproto.AtomWmTransientFor, xproto.AtomWindow)
		if err != nil {
			return 0
		}
		parent := xproto.Window(value)
		if !present || parent == 0 || parent == x.root {
			return window
		}
		if seen[parent] || x.x11OwnerPID(parent) != pid {
			return 0
		}
		window = parent
	}
	return 0
}

func (x *xClient) x11Word(window xproto.Window, property, typ xproto.Atom) (uint32, bool, error) {
	if property == 0 {
		return 0, false, nil
	}
	reply, err := xproto.GetProperty(x.conn, false, window, property, typ, 0, 1).Reply()
	if err != nil {
		return 0, false, err
	}
	if reply == nil {
		return 0, false, ErrUnavailable
	}
	if reply.Type == xproto.AtomNone {
		return 0, false, nil
	}
	if reply.Type != typ || reply.Format != 32 || reply.BytesAfter != 0 || len(reply.Value) != 4 {
		return 0, false, errors.New("invalid X11 window identity hint")
	}
	return xgb.Get32(reply.Value), true, nil
}

// x11ShellTypes holds the EWMH window types that mark shell surfaces. A zero
// atom means the X server never interned that name, so no window carries it.
type x11ShellTypes struct {
	property, dock, desktop xproto.Atom
}

func (x *xClient) x11ShellTypeAtoms() x11ShellTypes {
	var types x11ShellTypes
	types.property, _ = x.atom("_NET_WM_WINDOW_TYPE", true)
	types.dock, _ = x.atom("_NET_WM_WINDOW_TYPE_DOCK", true)
	types.desktop, _ = x.atom("_NET_WM_WINDOW_TYPE_DESKTOP", true)
	return types
}

// x11DockOrDesktop reports whether the managed client (or the top-level
// window itself) declares an EWMH DOCK or DESKTOP type. The hint is client
// supplied, so callers still require a verified local owner.
func (x *xClient) x11DockOrDesktop(item x11StackItem, types x11ShellTypes) bool {
	if types.property == 0 || (types.dock == 0 && types.desktop == 0) {
		return false
	}
	for _, window := range []xproto.Window{item.client, item.top} {
		reply, err := xproto.GetProperty(x.conn, false, window, types.property, xproto.AtomAtom, 0, 16).Reply()
		if err != nil || reply == nil || reply.Type != xproto.AtomAtom || reply.Format != 32 {
			continue
		}
		for i := 0; i+4 <= len(reply.Value); i += 4 {
			atom := xproto.Atom(xgb.Get32(reply.Value[i:]))
			if atom != 0 && (atom == types.dock || atom == types.desktop) {
				return true
			}
		}
		if item.client == item.top {
			break
		}
	}
	return false
}
