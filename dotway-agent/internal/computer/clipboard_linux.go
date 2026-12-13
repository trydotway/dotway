//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

type xClipboard struct {
	client    *xClient
	window    xproto.Window
	selection xproto.Atom
	utf8      xproto.Atom
	targets   xproto.Atom
	incr      xproto.Atom
	property  xproto.Atom
}

func openClipboard(ctx context.Context) (*xClipboard, error) {
	x, err := openX(ctx)
	if err != nil {
		return nil, err
	}
	c := &xClipboard{client: x}
	if err := c.init(); err != nil {
		x.close()
		return nil, err
	}
	return c, nil
}

func (c *xClipboard) init() error {
	x := c.client
	id, err := xproto.NewWindowId(x.conn)
	if err != nil {
		return err
	}
	c.window = id
	if err := xproto.CreateWindowChecked(x.conn, 0, id, x.root, 0, 0, 1, 1, 0,
		xproto.WindowClassInputOnly, 0, xproto.CwEventMask, []uint32{xproto.EventMaskPropertyChange}).Check(); err != nil {
		return err
	}
	for _, name := range []struct {
		name string
		dest *xproto.Atom
	}{
		{"CLIPBOARD", &c.selection},
		{"UTF8_STRING", &c.utf8},
		{"TARGETS", &c.targets},
		{"INCR", &c.incr},
		{"DOTWAY_CLIPBOARD", &c.property},
	} {
		*name.dest, err = x.atom(name.name, false)
		if err != nil {
			return err
		}
	}
	return nil
}

func (x11) ReadClipboard(ctx context.Context) (text string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	defer func() {
		if stopped := ctx.Err(); stopped != nil {
			text, err = "", stopped
		}
	}()
	c, err := openClipboard(ctx)
	if err != nil {
		return "", err
	}
	defer c.client.close()
	owner, err := xproto.GetSelectionOwner(c.client.conn, c.selection).Reply()
	if err != nil {
		return "", err
	}
	if owner.Owner == 0 {
		return "", nil
	}
	for _, target := range []xproto.Atom{c.utf8, xproto.AtomString} {
		value, supported, err := c.read(ctx, target)
		if err != nil || supported {
			return value, err
		}
	}
	return "", nil
}

func (c *xClipboard) read(ctx context.Context, target xproto.Atom) (string, bool, error) {
	conn := c.client.conn
	if err := xproto.ConvertSelectionChecked(conn, c.window, c.selection, target, c.property, 0).Check(); err != nil {
		return "", false, err
	}
	for {
		event, err := conn.WaitForEvent()
		if err != nil {
			return "", false, err
		}
		if event == nil {
			if ctx.Err() != nil {
				return "", false, ctx.Err()
			}
			return "", false, ErrUnavailable
		}
		notice, ok := event.(xproto.SelectionNotifyEvent)
		if !ok || notice.Requestor != c.window || notice.Selection != c.selection || notice.Target != target {
			continue
		}
		if notice.Property == 0 {
			return "", false, nil
		}
		if notice.Property != c.property {
			return "", false, errors.New("unexpected X11 clipboard response")
		}
		break
	}
	reply, err := xproto.GetProperty(conn, true, c.window, c.property, xproto.AtomAny, 0, MaxClipboardBytes/4).Reply()
	if err != nil {
		return "", false, err
	}
	var data []byte
	if reply.Type == c.incr {
		// Deleting a valid INCR header acknowledges the request. The owner then
		// sends the next property only after observing each deletion.
		if reply.Format != 32 || reply.BytesAfter != 0 || len(reply.Value) != 4 ||
			xgb.Get32(reply.Value) > MaxClipboardBytes {
			return "", false, errors.New("invalid or oversized X11 clipboard transfer header")
		}
		data, err = c.readIncremental(ctx, target)
		if err != nil {
			return "", false, err
		}
	} else {
		if !validClipboardProperty(reply, target, MaxClipboardBytes) {
			return "", false, errors.New("invalid or oversized X11 clipboard text")
		}
		data = reply.Value
	}
	value := string(data)
	if target == xproto.AtomString {
		value = latin1(data)
	}
	if len(value) > MaxClipboardBytes || !utf8.ValidString(value) {
		return "", false, errors.New("X11 clipboard contains invalid or oversized text")
	}
	return value, true, nil
}

func validClipboardProperty(reply *xproto.GetPropertyReply, target xproto.Atom, limit int) bool {
	return reply.Type == target && reply.Format == 8 && reply.BytesAfter == 0 && len(reply.Value) <= limit
}

func (c *xClipboard) readIncremental(ctx context.Context, target xproto.Atom) ([]byte, error) {
	conn := c.client.conn
	var data []byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		event, eventErr := conn.WaitForEvent()
		if eventErr != nil {
			return nil, eventErr
		}
		if event == nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, ErrUnavailable
		}
		update, ok := event.(xproto.PropertyNotifyEvent)
		if !ok || update.Window != c.window || update.Atom != c.property || update.State != xproto.PropertyNewValue {
			continue
		}
		left := MaxClipboardBytes - len(data)
		words := uint32(max(1, (left+3)/4))
		chunk, err := xproto.GetProperty(conn, true, c.window, c.property, xproto.AtomAny, 0, words).Reply()
		if err != nil {
			return nil, err
		}
		if chunk.Type == 0 {
			// Ignore an early notification for an already deleted property.
			continue
		}
		if !validClipboardProperty(chunk, target, left) {
			return nil, errors.New("invalid or oversized X11 clipboard transfer chunk")
		}
		if len(chunk.Value) == 0 {
			return data, nil
		}
		data = append(data, chunk.Value...)
	}
}

// X11 stores clipboard contents with the application owning the selection.
// Keep at most one owner alive and release it as soon as ownership is lost.
var xClipboardOwner struct {
	sync.Mutex
	done <-chan struct{}
}

func (x11) WriteClipboard(ctx context.Context, text string) error {
	if len(text) > MaxClipboardBytes || !utf8.ValidString(text) {
		return errors.New("invalid or oversized clipboard text")
	}
	xClipboardOwner.Lock()
	defer xClipboardOwner.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c, err := openClipboard(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}
	conn := c.client.conn
	fail := func(err error) error {
		c.client.close()
		return err
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	if err := xproto.SetSelectionOwnerChecked(conn, c.window, c.selection, 0).Check(); err != nil {
		return fail(err)
	}
	owner, err := xproto.GetSelectionOwner(conn, c.selection).Reply()
	if err != nil {
		return fail(err)
	}
	if owner.Owner != c.window {
		return fail(fmt.Errorf("%w: could not acquire X11 clipboard", ErrUnavailable))
	}

	done := make(chan struct{})
	previous := xClipboardOwner.done
	xClipboardOwner.done = done
	go c.serve(text, done)
	if previous != nil {
		// The previous owner receives SelectionClear when the new owner is set.
		select {
		case <-previous:
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	return nil
}

func (c *xClipboard) serve(text string, done chan<- struct{}) {
	x := c.client
	defer close(done)
	defer x.close()
	for {
		_ = x.wire.SetDeadline(time.Time{})
		event, err := x.conn.WaitForEvent()
		if err != nil || event == nil {
			return
		}
		switch e := event.(type) {
		case xproto.SelectionClearEvent:
			if e.Selection == c.selection && e.Owner == c.window {
				return
			}
		case xproto.SelectionRequestEvent:
			if e.Selection == c.selection && e.Owner == c.window {
				_ = x.wire.SetDeadline(time.Now().Add(time.Second))
				c.respond(e, text)
			}
		}
	}
}

func (c *xClipboard) respond(req xproto.SelectionRequestEvent, text string) {
	property := req.Property
	if property == 0 {
		property = req.Target
	}
	kind, format, data := c.selectionData(req.Target, text)
	if kind == 0 {
		property = 0
	} else {
		count := uint32(len(data) / (int(format) / 8))
		err := xproto.ChangePropertyChecked(c.client.conn, xproto.PropModeReplace, req.Requestor, property, kind, format, count, data).Check()
		if err != nil {
			property = 0
		}
	}
	notice := xproto.SelectionNotifyEvent{
		Time: req.Time, Requestor: req.Requestor, Selection: c.selection, Target: req.Target, Property: property,
	}
	_ = xproto.SendEventChecked(c.client.conn, false, req.Requestor, 0, string(notice.Bytes())).Check()
}

func (c *xClipboard) selectionData(target xproto.Atom, text string) (xproto.Atom, byte, []byte) {
	switch target {
	case c.targets:
		atoms := []xproto.Atom{c.targets, c.utf8}
		if data := latin1Bytes(text); data != nil {
			atoms = append(atoms, xproto.AtomString)
		}
		data := make([]byte, len(atoms)*4)
		for i, atom := range atoms {
			xgb.Put32(data[i*4:], uint32(atom))
		}
		return xproto.AtomAtom, 32, data
	case c.utf8:
		return target, 8, []byte(text)
	case xproto.AtomString:
		if data := latin1Bytes(text); data != nil {
			return target, 8, data
		}
	}
	return 0, 0, nil
}

func latin1Bytes(text string) []byte {
	data := make([]byte, 0, len(text))
	for _, r := range text {
		if r > 255 {
			return nil
		}
		data = append(data, byte(r))
	}
	return data
}
