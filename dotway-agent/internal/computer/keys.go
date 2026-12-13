package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
)

// Modifier is a bit set of keyboard modifiers held for one key chord.
type Modifier uint8

const (
	ModCtrl Modifier = 1 << iota
	ModAlt
	ModShift
	ModMeta // Windows key, macOS Command, X11 Super.
)

// KeyChord is one named key pressed while the modifiers are held.
// Key is a canonical lowercase name from KeyNames.
type KeyChord struct {
	Mods Modifier
	Key  string
}

// PlatformShortcut maps a portable Control chord to Command only when
// requested for Quartz. It preserves all other modifiers and named keys.
func (chord KeyChord) PlatformShortcut(platform string, enabled bool) KeyChord {
	if enabled && platform == "darwin" && chord.Mods&ModCtrl != 0 {
		chord.Mods = (chord.Mods &^ ModCtrl) | ModMeta
	}
	return chord
}

// ErrActivationDenied reports that the OS refused to bring a window forward.
// ErrActivationEffect reports a requested native focus or restore operation
// whose result could not be verified.
var ErrActivationEffect = errors.New("the window may have changed; observe before retrying")

var ErrActivationDenied = errors.New("the operating system refused to activate the window")

// ErrAppNotFound reports that no installed application matched the name.
var ErrAppNotFound = errors.New("no installed application matches the name")

// Keyer sends named keys with virtual-key semantics (never Unicode packets).
type Keyer interface {
	Key(context.Context, KeyChord) error
}

// NativeCapturer captures a region without the legacy 1440x900 downscale.
type NativeCapturer interface {
	CaptureNative(context.Context, *image.Rectangle) (image.Image, error)
}

// AppTarget selects an application window to activate. Exactly one field is set.
type AppTarget struct {
	App      string // display or executable name, for example "Excel"
	WindowID string // window_id from a prior observation
	ScopeID  string // scope_id from a prior observation
}

// AppController activates windows of installed applications and launches
// applications resolved from OS application registrations. It never runs a
// caller-supplied path or shell string.
type AppController interface {
	Activate(context.Context, AppTarget) (Window, error)
	OpenApp(context.Context, string) error
}

var keyAliases = map[string]string{
	"return": "enter", "esc": "escape", "del": "delete", "pgup": "pageup", "pgdn": "pagedown",
	"ins": "insert", "spacebar": "space", "arrowleft": "left", "arrowright": "right",
	"arrowup": "up", "arrowdown": "down", "bksp": "backspace", "back": "backspace",
	"-": "minus", "=": "equal", ",": "comma", ".": "period", "/": "slash", ";": "semicolon",
	"'": "quote", "`": "backquote", "[": "bracketleft", "]": "bracketright", "\\": "backslash",
}

var modifierNames = map[string]Modifier{
	"ctrl": ModCtrl, "control": ModCtrl, "alt": ModAlt, "option": ModAlt, "shift": ModShift,
	"win": ModMeta, "cmd": ModMeta, "command": ModMeta, "super": ModMeta, "meta": ModMeta,
}

// KeyNames lists every canonical key name accepted by ParseKeyChord.
var KeyNames = func() map[string]bool {
	names := map[string]bool{}
	for _, n := range []string{
		"enter", "tab", "escape", "backspace", "delete", "insert", "home", "end",
		"pageup", "pagedown", "left", "right", "up", "down", "space",
		"minus", "equal", "comma", "period", "slash", "semicolon", "quote",
		"backquote", "bracketleft", "bracketright", "backslash",
	} {
		names[n] = true
	}
	for c := 'a'; c <= 'z'; c++ {
		names[string(c)] = true
	}
	for c := '0'; c <= '9'; c++ {
		names[string(c)] = true
	}
	for i := 1; i <= 24; i++ {
		names[fmt.Sprintf("f%d", i)] = true
	}
	return names
}()

// ParseKeyChord parses "ctrl+t", "Enter", "shift+tab" or "f12".
func ParseKeyChord(text string) (KeyChord, error) {
	text = strings.ToLower(strings.TrimSpace(text))
	if text == "" || len(text) > 64 {
		return KeyChord{}, errors.New("keys must be a non-empty key or chord of at most 64 characters")
	}
	var parts []string
	if text == "+" {
		parts = []string{"equal"}
	} else {
		parts = strings.Split(text, "+")
	}
	var chord KeyChord
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if i < len(parts)-1 {
			mod, ok := modifierNames[part]
			if !ok {
				return KeyChord{}, fmt.Errorf("unknown modifier %q", part)
			}
			if chord.Mods&mod != 0 {
				return KeyChord{}, fmt.Errorf("modifier %q repeated", part)
			}
			chord.Mods |= mod
			continue
		}
		if alias, ok := keyAliases[part]; ok {
			part = alias
		}
		if _, isMod := modifierNames[part]; isMod {
			return KeyChord{}, errors.New("a chord must end with a non-modifier key")
		}
		if !KeyNames[part] {
			return KeyChord{}, fmt.Errorf("unknown key %q", part)
		}
		chord.Key = part
	}
	return chord, nil
}

// String renders the chord in canonical form, for receipts.
func (c KeyChord) String() string {
	var parts []string
	for _, m := range []struct {
		bit  Modifier
		name string
	}{{ModCtrl, "ctrl"}, {ModAlt, "alt"}, {ModShift, "shift"}, {ModMeta, "meta"}} {
		if c.Mods&m.bit != 0 {
			parts = append(parts, m.name)
		}
	}
	return strings.Join(append(parts, c.Key), "+")
}
