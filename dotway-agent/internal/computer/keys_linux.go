//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"

	"github.com/jezek/xgb/xproto"
)

var x11Keysyms = func() map[string]xproto.Keysym {
	m := map[string]xproto.Keysym{
		"enter": 0xff0d, "tab": 0xff09, "escape": 0xff1b, "backspace": 0xff08, "delete": 0xffff,
		"insert": 0xff63, "home": 0xff50, "end": 0xff57, "pageup": 0xff55, "pagedown": 0xff56,
		"left": 0xff51, "up": 0xff52, "right": 0xff53, "down": 0xff54, "space": 0x20,
		"minus": 0x2d, "equal": 0x3d, "comma": 0x2c, "period": 0x2e, "slash": 0x2f,
		"semicolon": 0x3b, "quote": 0x27, "backquote": 0x60, "bracketleft": 0x5b,
		"bracketright": 0x5d, "backslash": 0x5c,
	}
	for c := 'a'; c <= 'z'; c++ {
		m[string(c)] = xproto.Keysym(c)
	}
	for c := '0'; c <= '9'; c++ {
		m[string(c)] = xproto.Keysym(c)
	}
	for i := 1; i <= 24; i++ {
		m[fmt.Sprintf("f%d", i)] = xproto.Keysym(0xffbe + i - 1)
	}
	return m
}()

var x11ModifierKeysyms = []struct {
	bit Modifier
	sym xproto.Keysym
}{{ModCtrl, 0xffe3}, {ModAlt, 0xffe9}, {ModShift, 0xffe1}, {ModMeta, 0xffeb}}

func (x *xClient) keycodes(symbols ...xproto.Keysym) (map[xproto.Keysym]byte, error) {
	first, last := x.setup.MinKeycode, x.setup.MaxKeycode
	mapping, err := xproto.GetKeyboardMapping(x.conn, first, byte(int(last)-int(first)+1)).Reply()
	if err != nil {
		return nil, err
	}
	perKey := int(mapping.KeysymsPerKeycode)
	if perKey == 0 {
		return nil, errors.New("X11 keyboard map is empty")
	}
	want := map[xproto.Keysym]bool{}
	for _, s := range symbols {
		want[s] = true
	}
	found := map[xproto.Keysym]byte{}
	for index, symbol := range mapping.Keysyms {
		if index%perKey != 0 || !want[symbol] {
			continue
		}
		if _, ok := found[symbol]; !ok {
			found[symbol] = byte(int(first) + index/perKey)
		}
	}
	for _, s := range symbols {
		if _, ok := found[s]; !ok {
			return nil, fmt.Errorf("%w: key is unavailable in the active X11 keyboard layout", ErrUnavailable)
		}
	}
	return found, nil
}

// Key sends one chord through XTEST. Modifiers are always released.
func (x11) Key(ctx context.Context, chord KeyChord) (err error) {
	sym, ok := x11Keysyms[chord.Key]
	if !ok {
		return fmt.Errorf("%w: key %q is not mapped on X11", ErrUnavailable, chord.Key)
	}
	symbols := []xproto.Keysym{sym}
	for _, m := range x11ModifierKeysyms {
		if chord.Mods&m.bit != 0 {
			symbols = append(symbols, m.sym)
		}
	}
	x, err := openInput(ctx)
	if err != nil {
		return err
	}
	defer x.close()
	codes, err := x.keycodes(symbols...)
	if err != nil {
		return err
	}
	if err := checkInitialInput(ctx, nil); err != nil {
		return err
	}
	var pressed []byte
	defer func() {
		for i := len(pressed) - 1; i >= 0; i-- {
			err = errors.Join(err, x.input(xproto.KeyRelease, pressed[i], image.Point{}))
		}
	}()
	for _, m := range x11ModifierKeysyms {
		if chord.Mods&m.bit == 0 {
			continue
		}
		if err := checkInput(ctx, nil); err != nil {
			return err
		}
		if err := x.input(xproto.KeyPress, codes[m.sym], image.Point{}); err != nil {
			return err
		}
		pressed = append(pressed, codes[m.sym])
	}
	if err := checkInput(ctx, nil); err != nil {
		return err
	}
	return x.tap(xproto.KeyPress, xproto.KeyRelease, codes[sym])
}
