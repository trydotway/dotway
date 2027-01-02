//go:build linux && !android && cgo && pipewire

package computer

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

const uinputPath = "/dev/uinput"

// inputOrigin says what could have made a click.
type inputOrigin int

const (
	inputLocal    inputOrigin = iota // only a device of this computer
	inputRemote                      // a program: a remote control session is or was open
	inputLeftover                    // a program: GNOME kept a session that never started
	inputUnknown                     // the desktop gives no answer
)

// localInputGuard answers whether a click can only come from a device of this
// computer. Windows marks injected input; Wayland does not. On GNOME every
// injected click (Mutter's interface, the RemoteDesktop portal, libei, GNOME
// Remote Desktop) needs a Mutter remote desktop session. Any program of the
// user can open one, also a command that an AI agent runs, and libei works even
// before the session is started. Mutter lists the open sessions and announces
// the end of each, so one that lived at any time since the last look is always
// noticed.
type localInputGuard struct {
	conn    *dbus.Conn
	signals chan *dbus.Signal

	idle     map[string]time.Time // since when a session is seen that nobody starts
	clearing atomic.Bool
}

// A session that never starts is a leftover after this time, if the portal has
// no dialog open that could still start it.
var leftoverTime = 2 * time.Second

func newLocalInputGuard(ctx context.Context, conn *dbus.Conn) (*localInputGuard, error) {
	if unix.Access(uinputPath, unix.W_OK) == nil {
		return nil, fmt.Errorf("%w: programs on this device can imitate a mouse (%s), so an answer could not be told from an injected one", ErrUnavailable, uinputPath)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	g := &localInputGuard{conn: conn, signals: make(chan *dbus.Signal, 64), idle: map[string]time.Time{}}
	conn.Signal(g.signals)
	if err := conn.AddMatchSignalContext(ctx,
		dbus.WithMatchInterface(mutterRemoteName+".Session"), dbus.WithMatchMember("Closed")); err != nil {
		return nil, fmt.Errorf("%w: cannot watch for injected input", ErrUnavailable)
	}
	if err := conn.AddMatchSignalContext(ctx, dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, mutterRemoteName)); err != nil {
		return nil, fmt.Errorf("%w: cannot watch for injected input", ErrUnavailable)
	}
	if _, err := mutterSessions(ctx, conn); err != nil {
		return nil, fmt.Errorf("%w: this desktop cannot tell a local click from an injected one", ErrUnavailable)
	}
	return g, nil
}

// look says what could have clicked since the last look. The reply of the
// compositor comes after the end signal of every session that closed before it,
// so nothing slips through between a click and the look that follows it.
func (g *localInputGuard) look() inputOrigin {
	if g == nil {
		return inputUnknown
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	open, err := mutterSessions(ctx, g.conn)
	origin := inputLocal
	for more := true; more; {
		select {
		case signal, ok := <-g.signals:
			if !ok || signal == nil {
				return inputUnknown
			}
			// The bus also greets every connection with signals of its own.
			switch signal.Name {
			case mutterRemoteName + ".Session.Closed":
				// libei could also click through one that nobody started.
				if _, left := g.idle[path.Base(string(signal.Path))]; left && origin == inputLocal {
					origin = inputLeftover
				} else {
					origin = inputRemote
				}
			case "org.freedesktop.DBus.NameOwnerChanged":
				if len(signal.Body) > 0 && signal.Body[0] == mutterRemoteName {
					origin = inputRemote
				}
			}
		default:
			more = false
		}
	}
	if err != nil {
		return inputUnknown
	}
	if len(open) == 0 {
		clear(g.idle)
		return origin
	}
	return g.leftovers(ctx, open)
}

// leftovers looks at the open sessions and clears away those that a closed
// dialog left behind.
func (g *localInputGuard) leftovers(ctx context.Context, open []string) inputOrigin {
	origin := inputLeftover
	seen := map[string]time.Time{}
	busy := portalAsks(ctx, g.conn)
	for _, name := range open {
		if !mutterSessionIdle(ctx, g.conn, name) {
			origin = inputRemote
			continue
		}
		if busy {
			continue
		}
		since, known := g.idle[name]
		if !known {
			since = time.Now()
		}
		seen[name] = since
		if time.Since(since) >= leftoverTime && g.clearing.CompareAndSwap(false, true) {
			go func() {
				defer g.clearing.Store(false)
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_ = closeIdleMutterSession(ctx, name)
			}()
		}
	}
	g.idle = seen
	return origin
}

// portalAsks reports an open request of any program to the portal, such as a
// dialog that waits for the person.
func portalAsks(ctx context.Context, conn *dbus.Conn) bool {
	callers, err := busChildren(ctx, conn, portalDesktopName, portalDesktopPath+"/request")
	if err != nil {
		var refused dbus.Error
		return !errors.As(err, &refused) // no such object: nothing was ever asked
	}
	for _, caller := range callers {
		if requests, err := busChildren(ctx, conn, portalDesktopName, portalDesktopPath+"/request/"+dbus.ObjectPath(caller)); err == nil && len(requests) > 0 {
			return true
		}
	}
	return false
}
