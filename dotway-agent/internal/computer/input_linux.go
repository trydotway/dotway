//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"time"

	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

func openInput(ctx context.Context) (*xClient, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// An input pair must finish even if its caller cancels after the down event.
	x, err := openX(context.WithoutCancel(ctx))
	if err != nil {
		return nil, err
	}
	if err := xtest.Init(x.conn); err != nil {
		x.close()
		return nil, fmt.Errorf("%w: XTEST is unavailable", ErrUnavailable)
	}
	return x, nil
}

func (x *xClient) input(kind, detail byte, point image.Point) error {
	return xtest.FakeInputChecked(x.conn, kind, detail, 0, x.root, int16(point.X), int16(point.Y), 0).Check()
}

func (x *xClient) tap(down, up, detail byte) error {
	if err := x.input(down, detail, image.Point{}); err != nil {
		return err
	}
	return x.input(up, detail, image.Point{})
}

func (d x11) Click(ctx context.Context, point image.Point, button string, double bool) error {
	count := 1
	if double {
		count = 2
	}
	return d.ClickWithOptions(ctx, point, button, count, 0)
}

func (x11) ClickWithOptions(ctx context.Context, point image.Point, button string, count int, mods Modifier) (result error) {
	detail, ok := map[string]byte{"left": 1, "right": 3}[button]
	if !ok || count < 1 || count > 3 {
		return errors.New("unsupported mouse button or click count")
	}
	x, err := openInput(ctx)
	if err != nil {
		return err
	}
	defer x.close()
	var symbols []xproto.Keysym
	for _, modifier := range x11ModifierKeysyms {
		if mods&modifier.bit != 0 {
			symbols = append(symbols, modifier.sym)
		}
	}
	var codes map[xproto.Keysym]byte
	if len(symbols) != 0 {
		codes, err = x.keycodes(symbols...)
		if err != nil {
			return err
		}
		state, err := xproto.QueryKeymap(x.conn).Reply()
		if err != nil {
			return err
		}
		for _, code := range codes {
			if state.Keys[code/8]&(1<<(code%8)) != 0 {
				return errors.New("requested modifier is already held")
			}
		}
	}
	if err := x.movePointer(ctx, point); err != nil {
		return err
	}
	var pressed []byte
	defer func() {
		for i := len(pressed) - 1; i >= 0; i-- {
			result = errors.Join(result, x.input(xproto.KeyRelease, pressed[i], image.Point{}))
		}
	}()
	delay := time.Duration(0)
	if count > 1 {
		delay = x.clickInterval()
	}
	for _, symbol := range symbols {
		if err := checkInput(ctx, &point); err != nil {
			return err
		}
		code := codes[symbol]
		if err := x.input(xproto.KeyPress, code, image.Point{}); err != nil {
			return err
		}
		pressed = append(pressed, code)
	}
	for click := 0; click < count; click++ {
		if click != 0 {
			if err := wait(ctx, delay); err != nil {
				return err
			}
		}
		if err := checkInput(ctx, &point); err != nil {
			return err
		}
		if err := x.tap(xproto.ButtonPress, xproto.ButtonRelease, detail); err != nil {
			return err
		}
	}
	return nil
}

type xKey struct {
	code  byte
	shift bool
}

func keySymbol(r rune) xproto.Keysym {
	switch r {
	case '\n', '\r':
		return 0xff0d // Return
	case '\t':
		return 0xff09 // Tab
	}
	if r <= 0xff {
		return xproto.Keysym(r)
	}
	return xproto.Keysym(0x01000000 | r)
}

func (x *xClient) textKeys(text string) ([]xKey, byte, error) {
	first, last := x.setup.MinKeycode, x.setup.MaxKeycode
	mapping, err := xproto.GetKeyboardMapping(x.conn, first, byte(int(last)-int(first)+1)).Reply()
	if err != nil {
		return nil, 0, err
	}
	mods, err := xproto.GetModifierMapping(x.conn).Reply()
	if err != nil {
		return nil, 0, err
	}
	if mods.KeycodesPerModifier == 0 || len(mods.Keycodes) < int(mods.KeycodesPerModifier) {
		return nil, 0, errors.New("X11 keyboard has no shift key")
	}
	shift := byte(mods.Keycodes[0])
	pointer, err := xproto.QueryPointer(x.conn, x.root).Reply()
	if err != nil {
		return nil, 0, err
	}
	// Shift, Caps Lock, Control, Alt/AltGr and alternate XKB groups affect
	// translation. Avoid acting on a keyboard with a different active state.
	const incompatible = 1 | 2 | 4 | 8 | 32 | 64 | 128 | 0x6000
	if pointer.Mask&incompatible != 0 {
		return nil, 0, errors.New("X11 keyboard has active modifiers or a secondary layout")
	}

	perKey := int(mapping.KeysymsPerKeycode)
	if perKey == 0 {
		return nil, 0, errors.New("X11 keyboard map is empty")
	}
	keys := make(map[xproto.Keysym]xKey)
	for index, symbol := range mapping.Keysyms {
		column := index % perKey
		if column > 1 || symbol == 0 {
			continue
		}
		code := byte(int(first) + index/perKey)
		existing, found := keys[symbol]
		if !found || (existing.shift && column == 0) {
			keys[symbol] = xKey{code: code, shift: column == 1}
		}
	}
	events := make([]xKey, 0, len(text))
	for _, r := range text {
		event, ok := keys[keySymbol(r)]
		if !ok || (event.shift && shift == 0) {
			return nil, 0, errors.New("text contains a character unavailable in the active X11 keyboard layout")
		}
		events = append(events, event)
	}
	return events, shift, nil
}

func (x *xClient) typeKey(key xKey, shift byte) (err error) {
	if key.shift {
		if err := x.input(xproto.KeyPress, shift, image.Point{}); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, x.input(xproto.KeyRelease, shift, image.Point{})) }()
	}
	return x.tap(xproto.KeyPress, xproto.KeyRelease, key.code)
}

func (x11) Type(ctx context.Context, text string, delay time.Duration) error {
	x, err := openInput(ctx)
	if err != nil {
		return err
	}
	defer x.close()
	keys, shift, err := x.textKeys(text)
	if err != nil {
		return err
	}
	for i, key := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := x.typeKey(key, shift); err != nil {
			return err
		}
		if i+1 < len(keys) {
			if err := wait(ctx, delay); err != nil {
				return err
			}
		}
	}
	return nil
}
