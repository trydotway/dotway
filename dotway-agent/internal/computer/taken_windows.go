package computer

import (
	"context"
	"time"
	"unicode/utf16"
	"unsafe"
)

// SendInput only puts keys into the queue of the window. An application can
// leave them there: Notepad of Windows 11 (11.2310) takes in about one character
// each time a key wakes it and then sleeps again, although more are waiting. Of
// 600 characters sent at once 50 arrived, of 5 only 3; the rest came with the
// next keys, whenever those were sent, and a file saved meanwhile was cut off.
//
// The key state of a thread changes when the thread takes a key out of its
// queue, and a thread that is attached to it sees the same state. So a key that
// was sent last tells when everything before it has been taken in, whatever the
// application is, without reading anything of it. While one sleeps on its queue,
// releases of a key that nobody pressed wake it.
const (
	unusedKey     = 0xE8 // assigned to nothing, the usual key for this purpose
	characterKey  = 0xE7 // VK_PACKET, which carries a character
	typeChunk     = 200  // characters between two looks at the window
	takenStalled  = 15 * time.Millisecond
	typePatience  = 400 * time.Millisecond
	chordPatience = 150 * time.Millisecond
)

var (
	attachThreadInput = user32.NewProc("AttachThreadInput")
	getKeyState       = user32.NewProc("GetKeyState")
	windowThread      = user32.NewProc("GetWindowThreadProcessId")
)

// keyQueue watches the keys of the window with the focus. A nil one, for a window
// that cannot be watched, such as a console, says that everything was taken in.
type keyQueue struct{ me, target uintptr }

// watchKeys needs the thread to stay the same until close, as after beginWindows.
func watchKeys() *keyQueue {
	info := guiThreadInfo{size: uint32(unsafe.Sizeof(guiThreadInfo{}))}
	if ok, _, _ := getGUIThreadInfo.Call(0, uintptr(unsafe.Pointer(&info))); ok == 0 {
		return nil
	}
	window := info.focus
	if window == 0 {
		window = info.active
	}
	q := &keyQueue{}
	q.me, _, _ = threadID.Call()
	q.target, _, _ = windowThread.Call(uintptr(window), 0)
	if q.target == 0 || q.target == q.me {
		return nil
	}
	if ok, _, _ := attachThreadInput.Call(q.me, q.target, 1); ok == 0 {
		return nil
	}
	return q
}

func (q *keyQueue) close() {
	if q != nil {
		attachThreadInput.Call(q.me, q.target, 0)
	}
}

// state says of a key, as far as the window took its keys in, whether it is down
// and a bit that changes with each press.
func (q *keyQueue) state(vk uint16) (down bool, presses uintptr) {
	if q == nil {
		return false, 0
	}
	state, _, _ := getKeyState.Call(uintptr(vk))
	return state&0x8000 != 0, state & 1
}

// pressed reports whether one press of vk was taken in since before and all of
// keys are up again. Only then the window is done with the press: it asks for the
// state of Ctrl while it works on it, and that state is lost with the watch.
func (q *keyQueue) pressed(vk uint16, before uintptr, keys []uint16) bool {
	if _, now := q.state(vk); now == before {
		return false
	}
	for _, key := range keys {
		if down, _ := q.state(key); down {
			return false
		}
	}
	return true
}

// taken waits until pressed. It gives up when nothing moves for patience, since
// the keys were sent either way. The error is only that of ctx.
func (q *keyQueue) taken(ctx context.Context, vk uint16, before uintptr, keys []uint16, patience time.Duration) error {
	if q == nil {
		return nil
	}
	_, characters := q.state(characterKey)
	moved, asleep := time.Now(), false
	for !q.pressed(vk, before, keys) {
		if _, now := q.state(characterKey); now != characters {
			characters, moved = now, time.Now()
		}
		still := time.Since(moved)
		if still > patience {
			return nil
		}
		if asleep = asleep || still > takenStalled; asleep {
			_ = submitWindows([]winInput{virtualKeyInput(unusedKey, true)})
		}
		if err := wait(ctx, time.Millisecond); err != nil {
			return err
		}
	}
	return nil
}

// typeAtOnce sends the text in chunks and waits until each was taken in.
func typeAtOnce(ctx context.Context, text string) error {
	units := utf16.Encode([]rune(text))
	for sent := false; len(units) > 0; sent = true {
		if sent {
			if err := checkWindowsKeyboard(ctx, true); err != nil {
				return err
			}
		}
		n := min(typeChunk, len(units))
		if n < len(units) && utf16.IsSurrogate(rune(units[n-1])) && units[n-1] < 0xDC00 {
			n-- // the second half belongs to it
		}
		if err := typeUnits(ctx, units[:n]); err != nil {
			return err
		}
		units = units[n:]
	}
	return nil
}

func typeUnits(ctx context.Context, units []uint16) error {
	queue := watchKeys()
	defer queue.close()
	events := make([]winInput, 0, len(units)*2+2)
	for _, unit := range units {
		events = append(events, keyboardInput(unit, false), keyboardInput(unit, true))
	}
	last := uint16(characterKey)
	if queue != nil && len(units) > 1 {
		last = unusedKey
		events = append(events, virtualKeyInput(last, false), virtualKeyInput(last, true))
	}
	_, before := queue.state(last)
	if err := submitWindows(events); err != nil {
		return err
	}
	return queue.taken(ctx, last, before, []uint16{last}, typePatience)
}

// systemChord reports a chord that Windows itself takes, so no window sees it.
func systemChord(chord KeyChord) bool {
	return chord.Mods&ModMeta != 0 ||
		chord.Mods&ModAlt != 0 && (chord.Key == "tab" || chord.Key == "escape") ||
		chord.Mods&ModCtrl != 0 && chord.Key == "escape"
}
