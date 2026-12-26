//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"slices"
	"time"
	"unicode"

	"github.com/jezek/xgb/xproto"
)

// Text entry on X11. XTEST can only press keycodes, so a character that is not
// on the active layout, such as most accented Vietnamese letters on a US
// keyboard, is put on a keycode that no key uses, typed, and taken off again
// (Spec012 FR-012-023). Existing keys are never changed.

const (
	// Applications learn about a new keyboard map through an event. They need a
	// moment before the first key, and must have read the last key before the
	// old map returns.
	x11MapSettle = 60 * time.Millisecond
	x11MapGrace  = 150 * time.Millisecond
)

var errX11Text = errors.New("text contains a character unavailable in the active X11 keyboard layout")

type xKey struct {
	code  byte
	shift bool
}

type xLayout struct {
	keys   map[xproto.Keysym]xKey
	shift  byte
	spare  []byte // keycodes without any symbol
	perKey int
}

// xRun is a part of the text that one keyboard map can type.
type xRun struct {
	borrowed []xproto.Keysym // symbols to place on spare keycodes
	keys     []xKey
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

func (x *xClient) layout() (xLayout, error) {
	first, last := x.setup.MinKeycode, x.setup.MaxKeycode
	mapping, err := xproto.GetKeyboardMapping(x.conn, first, byte(int(last)-int(first)+1)).Reply()
	if err != nil {
		return xLayout{}, err
	}
	mods, err := xproto.GetModifierMapping(x.conn).Reply()
	if err != nil {
		return xLayout{}, err
	}
	if mods.KeycodesPerModifier == 0 || len(mods.Keycodes) < int(mods.KeycodesPerModifier) {
		return xLayout{}, errors.New("X11 keyboard has no shift key")
	}
	pointer, err := xproto.QueryPointer(x.conn, x.root).Reply()
	if err != nil {
		return xLayout{}, err
	}
	// Shift, Caps Lock, Control, Alt/AltGr and alternate XKB groups affect
	// translation. Avoid acting on a keyboard with a different active state.
	const incompatible = 1 | 2 | 4 | 8 | 32 | 64 | 128 | 0x6000
	if pointer.Mask&incompatible != 0 {
		return xLayout{}, errors.New("X11 keyboard has active modifiers or a secondary layout")
	}
	l := xLayout{keys: map[xproto.Keysym]xKey{}, shift: byte(mods.Keycodes[0]), perKey: int(mapping.KeysymsPerKeycode)}
	if l.perKey == 0 {
		return xLayout{}, errors.New("X11 keyboard map is empty")
	}
	for index := 0; index+l.perKey <= len(mapping.Keysyms); index += l.perKey {
		code, symbols := byte(int(first)+index/l.perKey), mapping.Keysyms[index:index+l.perKey]
		if !slices.ContainsFunc(symbols, func(s xproto.Keysym) bool { return s != 0 }) {
			if !slices.Contains(mods.Keycodes, xproto.Keycode(code)) {
				l.spare = append(l.spare, code)
			}
			continue
		}
		for column, symbol := range symbols[:min(2, l.perKey)] {
			existing, found := l.keys[symbol]
			if symbol != 0 && (!found || existing.shift && column == 0) {
				l.keys[symbol] = xKey{code: code, shift: column == 1}
			}
		}
	}
	return l, nil
}

// plan resolves the whole text before any input is sent. Only visible
// characters may be borrowed; control and invisible formatting characters are
// refused as before.
func (l xLayout) plan(text string) ([]xRun, error) {
	capacity := len(l.spare)
	if l.shift != 0 && l.perKey > 1 {
		capacity *= 2
	}
	var runs []xRun
	var run xRun
	placed := map[xproto.Keysym]xKey{}
	for _, r := range text {
		symbol := keySymbol(r)
		key, ok := l.keys[symbol]
		if ok && key.shift && l.shift == 0 {
			ok = false
		}
		if !ok {
			key, ok = placed[symbol]
		}
		if !ok {
			if capacity == 0 || r == unicode.ReplacementChar || !unicode.IsGraphic(r) {
				return nil, errX11Text
			}
			if len(run.borrowed) == capacity {
				runs = append(runs, run)
				run, placed = xRun{}, map[xproto.Keysym]xKey{}
			}
			n := len(run.borrowed)
			key = xKey{code: l.spare[n%len(l.spare)], shift: n >= len(l.spare)}
			placed[symbol] = key
			run.borrowed = append(run.borrowed, symbol)
		}
		run.keys = append(run.keys, key)
	}
	return append(runs, run), nil
}

// borrow places the symbols of a run on spare keycodes and returns the function
// that takes them off again. That function must run even after a failure or a
// cancellation. It leaves a keycode alone if somebody else changed it meanwhile.
func (x *xClient) borrow(l xLayout, symbols []xproto.Keysym) (restore func() error, err error) {
	if len(symbols) == 0 {
		return func() error { return nil }, nil
	}
	used := l.spare[:min(len(symbols), len(l.spare))]
	want := make([][]xproto.Keysym, len(used))
	for i := range used {
		// Both levels are always set. A single letter would otherwise stand for
		// its lower and upper case, and a capital would be typed in lower case.
		row := make([]xproto.Keysym, l.perKey)
		for column := range row[:min(2, l.perKey)] {
			row[column] = symbols[i]
			if other := i + len(used); column == 1 && other < len(symbols) {
				row[column] = symbols[other]
			}
		}
		want[i] = row
	}
	restore = func() error {
		var failed error
		for i, code := range used {
			current, err := xproto.GetKeyboardMapping(x.conn, xproto.Keycode(code), 1).Reply()
			if err != nil {
				failed = errors.Join(failed, err)
				continue
			}
			if !stillBorrowed(current.Keysyms, want[i]) {
				continue
			}
			failed = errors.Join(failed, xproto.ChangeKeyboardMappingChecked(x.conn, 1, xproto.Keycode(code), byte(l.perKey), make([]xproto.Keysym, l.perKey)).Check())
		}
		if failed != nil {
			return fmt.Errorf("restore the X11 keyboard map: %w", failed)
		}
		return nil
	}
	for i, code := range used {
		if err := xproto.ChangeKeyboardMappingChecked(x.conn, 1, xproto.Keycode(code), byte(l.perKey), want[i]).Check(); err != nil {
			return nil, errors.Join(err, restore())
		}
	}
	return restore, nil
}

// stillBorrowed reports whether a keycode has only the two symbols we gave it.
// The server repeats them for the second keyboard group.
func stillBorrowed(row, ours []xproto.Keysym) bool {
	for column, symbol := range row {
		if symbol != 0 && symbol != ours[column%min(2, len(ours))] {
			return false
		}
	}
	return len(row) != 0 && row[0] == ours[0]
}

// textKeys resolves text that the active layout can type as it is. The display
// runtime of Spec011 uses it: it reports each event and borrows no keycode.
func (x *xClient) textKeys(text string) ([]xKey, byte, error) {
	layout, err := x.layout()
	if err != nil {
		return nil, 0, err
	}
	runs, err := layout.plan(text)
	if err != nil {
		return nil, 0, err
	}
	if len(runs) != 1 || len(runs[0].borrowed) != 0 {
		return nil, 0, errX11Text
	}
	return runs[0].keys, layout.shift, nil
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
	layout, err := x.layout()
	if err != nil {
		return err
	}
	runs, err := layout.plan(text)
	if err != nil {
		return err
	}
	for i, run := range runs {
		if err := x.typeRun(ctx, layout, run, delay); err != nil {
			return err
		}
		if i+1 < len(runs) {
			if err := wait(ctx, delay); err != nil {
				return err
			}
		}
	}
	return nil
}

func (x *xClient) typeRun(ctx context.Context, layout xLayout, run xRun, delay time.Duration) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	restore, err := x.borrow(layout, run.borrowed)
	if err != nil {
		return err
	}
	sent := false
	defer func() {
		if sent && len(run.borrowed) != 0 {
			time.Sleep(x11MapGrace) // also after a stop: no more keys follow
		}
		err = errors.Join(err, restore())
	}()
	if len(run.borrowed) != 0 {
		if err := wait(ctx, x11MapSettle); err != nil {
			return err
		}
	}
	for i, key := range run.keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		sent = true
		if err := x.typeKey(key, layout.shift); err != nil {
			return err
		}
		if i+1 < len(run.keys) {
			if err := wait(ctx, delay); err != nil {
				return err
			}
		}
	}
	return nil
}
