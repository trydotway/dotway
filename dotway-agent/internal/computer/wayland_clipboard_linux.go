//go:build linux && !android

package computer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

const (
	clipboardLimit = 1 << 20
	// GNOME itself reads every new clipboard once, to keep it. Only what comes
	// after the shortcut is the program.
	clipboardKeeps  = 400 * time.Millisecond
	clipboardQuiet  = 120 * time.Millisecond
	clipboardAnswer = 1500 * time.Millisecond
	secretHint      = "x-kde-passwordManagerHint"
)

var clipboardText = []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain"}

// waylandClipboard writes a text through the clipboard of an input session.
// What the person had there comes back afterwards, and never leaves this file.
type waylandClipboard struct {
	conn    *dbus.Conn
	session dbus.ObjectPath

	mu     sync.Mutex
	kinds  []string // of the present clipboard
	own    bool     // this session has put its offer there
	offer  []byte
	served int
	at     time.Time // the last time that someone took the text
	open   int       // transfers that run now
}

func newWaylandClipboard(conn *dbus.Conn, session dbus.ObjectPath) *waylandClipboard {
	return &waylandClipboard{conn: conn, session: session}
}

func (c *waylandClipboard) signal(signal *dbus.Signal) {
	if len(signal.Body) < 2 || signal.Body[0] != c.session {
		return
	}
	switch signal.Name {
	case portalClipboard + ".SelectionOwnerChanged":
		options, _ := signal.Body[1].(map[string]dbus.Variant)
		own, _ := options["session_is_owner"].Value().(bool)
		kinds := clipboardKinds(options["mime_types"].Value())
		c.mu.Lock()
		if c.own = own; !own {
			c.kinds = kinds
		}
		c.mu.Unlock()
	case portalClipboard + ".SelectionTransfer":
		if len(signal.Body) == 3 {
			if serial, ok := signal.Body[2].(uint32); ok {
				go c.serve(serial)
			}
		}
	}
}

// clipboardKinds: the portal sends the list bare or as a tuple.
func clipboardKinds(value any) []string {
	switch v := value.(type) {
	case []string:
		return slices.Clone(v)
	case []any:
		if len(v) == 1 {
			return clipboardKinds(v[0])
		}
	}
	return nil
}

func (c *waylandClipboard) call(ctx context.Context, method string, args ...any) *dbus.Call {
	return c.conn.Object(portalDesktopName, portalDesktopPath).CallWithContext(ctx, portalClipboard+"."+method, 0, append([]any{c.session}, args...)...)
}

func (c *waylandClipboard) serve(serial uint32) {
	c.mu.Lock()
	offer := c.offer
	c.open++
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), clipboardAnswer)
	defer cancel()
	ok := false
	var fd dbus.UnixFD
	if err := c.call(ctx, "SelectionWrite", serial).Store(&fd); err == nil {
		if file, err := clipboardFile(fd, ctx); err == nil {
			_, err = file.Write(offer)
			ok = errors.Join(err, file.Close()) == nil
		}
	}
	_ = c.call(ctx, "SelectionWriteDone", serial, ok).Err
	c.mu.Lock()
	defer c.mu.Unlock()
	c.open--
	if ok {
		c.served++
		c.at = time.Now()
	}
}

// drop forgets the text at the end of the session. GNOME has its own copy.
func (c *waylandClipboard) drop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offer, c.own = nil, false
}

func clipboardFile(fd dbus.UnixFD, ctx context.Context) (*os.File, error) {
	if err := unix.SetNonblock(int(fd), true); err != nil {
		_ = unix.Close(int(fd))
		return nil, err
	}
	file := os.NewFile(uintptr(fd), "clipboard")
	if deadline, ok := ctx.Deadline(); ok {
		_ = file.SetDeadline(deadline)
	}
	return file, nil
}

func (c *waylandClipboard) set(ctx context.Context, text []byte) error {
	// A copy: the person can paste it as long as this session is open.
	c.mu.Lock()
	c.offer = bytes.Clone(text)
	c.mu.Unlock()
	err := c.call(ctx, "SetSelection", map[string]dbus.Variant{"mime_types": dbus.MakeVariant(clipboardText)}).Err
	if err == nil {
		c.mu.Lock()
		c.own = true
		c.mu.Unlock()
	}
	return err
}

// taken waits until somebody read the text after the given count, and then
// until it is quiet.
func (c *waylandClipboard) taken(ctx context.Context, after int, limit time.Duration) (int, bool) {
	end := time.Now().Add(limit)
	for {
		c.mu.Lock()
		served, quiet := c.served, c.open == 0 && time.Since(c.at) >= clipboardQuiet
		c.mu.Unlock()
		if served > after && quiet {
			return served, true
		}
		if ctx.Err() != nil || served <= after && time.Now().After(end) || time.Now().After(end.Add(clipboardAnswer)) {
			return served, served > after
		}
		pause(ctx, 10*time.Millisecond)
	}
}

func (c *waylandClipboard) read(ctx context.Context, kind string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, clipboardAnswer)
	defer cancel()
	var fd dbus.UnixFD
	if err := c.call(ctx, "SelectionRead", kind).Store(&fd); err != nil {
		return nil, err
	}
	file, err := clipboardFile(fd, ctx)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, clipboardLimit+1))
	if err == nil && len(raw) > clipboardLimit {
		err = errors.New("the clipboard is too large to keep")
	}
	return raw, err
}

// paste puts the text into the clipboard, sends the shortcut and puts back what
// was there. lost: it was not only text.
func (c *waylandClipboard) paste(ctx context.Context, text string, shortcut func(context.Context) error) (lost bool, err error) {
	if err := checkInput(ctx, nil); err != nil {
		return false, inputNotSent(err)
	}
	// After the first text of a session the clipboard holds what Dotway put back.
	// Mutter refuses to read that, and xdg-desktop-portal-gnome 46 ends with every
	// refused read, with all sessions of all programs.
	var before []byte
	c.mu.Lock()
	own, kinds := c.own, slices.Clone(c.kinds)
	if own {
		before, kinds = bytes.Clone(c.offer), nil
	}
	c.mu.Unlock()
	if slices.Contains(kinds, secretHint) {
		return false, inputNotSent(errors.New("CLIPBOARD_SECRET: a password manager has a password in the clipboard. Try again when it is gone"))
	}
	for _, kind := range clipboardText {
		if slices.Contains(kinds, kind) {
			if before, err = c.read(ctx, kind); err != nil {
				before, lost = nil, true
			}
			break
		}
	}
	lost = lost || slices.ContainsFunc(kinds, func(kind string) bool { return !plainText(kind) })
	defer clear(before)
	back := func() {
		again, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*clipboardAnswer)
		defer cancel()
		c.mu.Lock()
		served := c.served
		c.mu.Unlock()
		if c.set(again, before) == nil {
			c.taken(again, served, clipboardKeeps)
		}
	}
	c.mu.Lock()
	served := c.served
	c.mu.Unlock()
	if err := c.set(ctx, []byte(text)); err != nil {
		return false, inputNotSent(fmt.Errorf("%w: the clipboard did not take the text", ErrUnavailable))
	}
	defer back()
	served, _ = c.taken(ctx, served, clipboardKeeps)
	if err := shortcut(ctx); err != nil {
		return lost, err
	}
	if _, ok := c.taken(ctx, served, clipboardAnswer); !ok {
		if err := ctx.Err(); err != nil {
			return lost, err
		}
		return lost, ErrTextNotTaken
	}
	return lost, nil
}

func plainText(kind string) bool {
	switch kind {
	case "UTF8_STRING", "STRING", "TEXT", "COMPOUND_TEXT", "TARGETS", "TIMESTAMP", "MULTIPLE", "SAVE_TARGETS":
		return true
	}
	return strings.HasPrefix(kind, "text/plain")
}
