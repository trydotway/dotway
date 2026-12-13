package computer

import (
	"context"
	"fmt"
)

// macOS virtual keycodes (ANSI layout positions) for canonical key names.
var darwinKeycodes = map[string]uint16{
	"a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9,
	"b": 11, "q": 12, "w": 13, "e": 14, "r": 15, "y": 16, "t": 17, "1": 18, "2": 19,
	"3": 20, "4": 21, "6": 22, "5": 23, "equal": 24, "9": 25, "7": 26, "minus": 27,
	"8": 28, "0": 29, "bracketright": 30, "o": 31, "u": 32, "bracketleft": 33, "i": 34,
	"p": 35, "enter": 36, "l": 37, "j": 38, "quote": 39, "k": 40, "semicolon": 41,
	"backslash": 42, "comma": 43, "slash": 44, "n": 45, "m": 46, "period": 47,
	"tab": 48, "space": 49, "backquote": 50, "backspace": 51, "escape": 53,
	"f1": 122, "f2": 120, "f3": 99, "f4": 118, "f5": 96, "f6": 97, "f7": 98, "f8": 100,
	"f9": 101, "f10": 109, "f11": 103, "f12": 111, "f13": 105, "f14": 107, "f15": 113,
	"home": 115, "pageup": 116, "delete": 117, "end": 119, "pagedown": 121,
	"left": 123, "right": 124, "down": 125, "up": 126,
}

func darwinFlags(mods Modifier) uint64 {
	var flags uint64
	if mods&ModShift != 0 {
		flags |= 0x20000
	}
	if mods&ModCtrl != 0 {
		flags |= 0x40000
	}
	if mods&ModAlt != 0 {
		flags |= 0x80000
	}
	if mods&ModMeta != 0 {
		flags |= 0x100000
	}
	return flags
}

// Key posts one chord as a virtual-key down/up pair carrying modifier flags.
func (quartzDesktop) Key(ctx context.Context, chord KeyChord) error {
	code, ok := darwinKeycodes[chord.Key]
	if !ok {
		return fmt.Errorf("%w: key %q is not mapped on macOS", ErrUnavailable, chord.Key)
	}
	q, err := beginQuartz(ctx)
	if err != nil {
		return err
	}
	if err := q.checkInput(); err != nil {
		return err
	}
	down, up := q.makeKeyEvent(0, code, true), q.makeKeyEvent(0, code, false)
	if down != 0 && up != 0 && q.setFlags != nil {
		flags := darwinFlags(chord.Mods)
		q.setFlags(down, flags)
		q.setFlags(up, flags)
	}
	return q.postPair(down, up, 0)
}
