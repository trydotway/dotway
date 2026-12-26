package computer

import (
	"context"
	"fmt"
	"unsafe"
)

var mapVirtualKey = user32.NewProc("MapVirtualKeyW")

const (
	keyEventExtended = 0x0001
	keyEventKeyUp    = 0x0002
)

// Windows virtual-key codes for canonical key names.
var windowsVK = func() map[string]uint16 {
	m := map[string]uint16{
		"enter": 0x0D, "tab": 0x09, "escape": 0x1B, "backspace": 0x08, "delete": 0x2E,
		"insert": 0x2D, "home": 0x24, "end": 0x23, "pageup": 0x21, "pagedown": 0x22,
		"left": 0x25, "up": 0x26, "right": 0x27, "down": 0x28, "space": 0x20,
		"minus": 0xBD, "equal": 0xBB, "comma": 0xBC, "period": 0xBE, "slash": 0xBF,
		"semicolon": 0xBA, "quote": 0xDE, "backquote": 0xC0, "bracketleft": 0xDB,
		"bracketright": 0xDD, "backslash": 0xDC,
	}
	for c := 'a'; c <= 'z'; c++ {
		m[string(c)] = uint16('A' + (c - 'a'))
	}
	for c := '0'; c <= '9'; c++ {
		m[string(c)] = uint16(c)
	}
	for i := 1; i <= 24; i++ {
		m[fmt.Sprintf("f%d", i)] = uint16(0x70 + i - 1)
	}
	return m
}()

var windowsExtendedVK = map[uint16]bool{
	0x2E: true, 0x2D: true, 0x24: true, 0x23: true, 0x21: true, 0x22: true,
	0x25: true, 0x26: true, 0x27: true, 0x28: true,
}

var windowsModifierVK = []struct {
	bit Modifier
	vk  uint16
}{{ModCtrl, 0x11}, {ModAlt, 0x12}, {ModShift, 0x10}, {ModMeta, 0x5B}}

func virtualKeyInput(vk uint16, release bool) winInput {
	evt := winInput{kind: 1}
	key := (*keyInput)(unsafe.Pointer(&evt.union))
	scan, _, _ := mapVirtualKey.Call(uintptr(vk), 0) // MAPVK_VK_TO_VSC
	key.vk, key.scan = vk, uint16(scan)
	if windowsExtendedVK[vk] || vk == 0x5B {
		key.flags |= keyEventExtended
	}
	if release {
		key.flags |= keyEventKeyUp
	}
	return evt
}

// windowsChordEvents builds the down/up sequence for one chord. Modifiers
// are pressed first and released last, in reverse order.
func windowsChordEvents(chord KeyChord) ([]winInput, error) {
	vk, ok := windowsVK[chord.Key]
	if !ok {
		return nil, fmt.Errorf("%w: key %q is not mapped on Windows", ErrUnavailable, chord.Key)
	}
	var mods []uint16
	for _, m := range windowsModifierVK {
		if chord.Mods&m.bit != 0 {
			mods = append(mods, m.vk)
		}
	}
	events := make([]winInput, 0, 2*len(mods)+2)
	for _, m := range mods {
		events = append(events, virtualKeyInput(m, false))
	}
	events = append(events, virtualKeyInput(vk, false), virtualKeyInput(vk, true))
	for i := len(mods) - 1; i >= 0; i-- {
		events = append(events, virtualKeyInput(mods[i], true))
	}
	return events, nil
}

// Key sends one chord with virtual-key codes in a single SendInput call.
// If the call is partially rejected, every modifier is released.
func (winDesktop) Key(ctx context.Context, chord KeyChord) error {
	events, err := windowsChordEvents(chord)
	if err != nil {
		return err
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return err
	}
	defer end()
	if WorkWindow(ctx) != "" {
		return errWorkKeys
	}
	if err := checkWindowsKeyboard(ctx, false); err != nil {
		return err
	}
	if ctx.Value(inputCheckKey{}) != nil {
		// Key chords must not combine with physical modifiers held by the user.
		for _, vk := range []uintptr{0x10, 0x11, 0x12, 0x5B, 0x5C} {
			state, _, _ := getAsyncKeyState.Call(vk)
			if state&0x8000 != 0 {
				return fmt.Errorf("%w: %w", ErrInputNotSent, ErrScopeDenied)
			}
		}
	}
	var queue *keyQueue
	if !systemChord(chord) {
		queue = watchKeys()
		defer queue.close()
	}
	vk := windowsVK[chord.Key]
	keys := []uint16{vk}
	for _, m := range windowsModifierVK {
		if chord.Mods&m.bit != 0 {
			keys = append(keys, m.vk)
		}
	}
	_, before := queue.state(vk)
	if err := submitWindows(events); err != nil {
		var release []winInput
		for i := len(windowsModifierVK) - 1; i >= 0; i-- {
			if chord.Mods&windowsModifierVK[i].bit != 0 {
				release = append(release, virtualKeyInput(windowsModifierVK[i].vk, true))
			}
		}
		if len(release) > 0 {
			size := unsafe.Sizeof(release[0])
			sendInput.Call(uintptr(len(release)), uintptr(unsafe.Pointer(&release[0])), size)
		}
		return err
	}
	return queue.taken(ctx, vk, before, keys, chordPatience)
}
