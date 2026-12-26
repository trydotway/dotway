package computer

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestTextIsSentInWholeCharacters(t *testing.T) {
	// A nil queue is what a window gives that cannot be watched.
	var none *keyQueue
	if down, _ := none.state(unusedKey); down || none.taken(context.Background(), unusedKey, 0, []uint16{unusedKey}, time.Hour) != nil {
		t.Fatal("a window that cannot be watched has to count as done")
	}
	none.close()
	for chord, system := range map[KeyChord]bool{
		{Key: "s", Mods: ModCtrl}: false, {Key: "f4", Mods: ModAlt}: false, {Key: "escape"}: false,
		{Key: "r", Mods: ModMeta}: true, {Key: "tab", Mods: ModAlt}: true, {Key: "escape", Mods: ModCtrl | ModShift}: true,
	} {
		if systemChord(chord) != system {
			t.Errorf("%v: %v", chord, !system)
		}
	}
}

// editorText is what the text field with the keyboard focus holds.
func editorText(t *testing.T) string {
	t.Helper()
	info := guiThreadInfo{size: uint32(unsafe.Sizeof(guiThreadInfo{}))}
	if ok, _, _ := getGUIThreadInfo.Call(0, uintptr(unsafe.Pointer(&info))); ok == 0 || info.focus == 0 {
		t.Fatal("no focus")
	}
	const getText, getTextLength, abortIfHung = 0x0D, 0x0E, 2
	send := user32.NewProc("SendMessageTimeoutW")
	var n, got uintptr
	if ok, _, _ := send.Call(uintptr(info.focus), getTextLength, 0, 0, abortIfHung, 3000, uintptr(unsafe.Pointer(&n))); ok == 0 {
		t.Fatal("the window does not answer")
	}
	buf := make([]uint16, n+2)
	send.Call(uintptr(info.focus), getText, n+1, uintptr(unsafe.Pointer(&buf[0])), abortIfHung, 3000, uintptr(unsafe.Pointer(&got)))
	return strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(utf16.Decode(buf[:got])))
}

// TestNativeTyping types into the editor whose window title contains
// DOTWAY_NATIVE_TYPING_TITLE and reads it at once, without waiting. It replaces
// what the editor holds and saves nothing.
func TestNativeTyping(t *testing.T) {
	title := os.Getenv("DOTWAY_NATIVE_TYPING_TITLE")
	if title == "" {
		t.Skip("set DOTWAY_NATIVE_TYPING_TITLE to the title of an open editor that may be overwritten")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	d := winDesktop{}
	if app := os.Getenv("DOTWAY_NATIVE_TYPING_APP"); app != "" {
		if _, err := d.ActivateScoped(ctx, AppTarget{App: app}, func(Window) error { return nil }); err != nil {
			t.Fatal(err)
		}
	} else {
		name, _ := windows.UTF16PtrFromString(title)
		h, _, _ := user32.NewProc("FindWindowW").Call(0, uintptr(unsafe.Pointer(name)))
		if h == 0 {
			t.Fatal("no such window")
		}
		var r struct{ l, t, r, b int32 }
		user32.NewProc("GetWindowRect").Call(h, uintptr(unsafe.Pointer(&r)))
		user32.NewProc("SetCursorPos").Call(uintptr((r.l+r.r)/2), uintptr((r.t+r.b)/2))
		_ = submitWindows([]winInput{{union: mouseInput{flags: 2}}, {union: mouseInput{flags: 4}}})
		time.Sleep(500 * time.Millisecond)
	}
	if w, err := d.ActiveWindow(ctx); err != nil || !strings.Contains(w.Title, title) {
		t.Fatalf("%q %v", w.Title, err)
	}
	key := func(chord KeyChord) {
		t.Helper()
		if err := d.Key(ctx, chord); err != nil {
			t.Fatal(err)
		}
	}
	var long strings.Builder
	for i := range 45 {
		fmt.Fprintf(&long, "%03d The quick brown fox, aaa bbb ccc; ti\u1ebfng Vi\u1ec7t c\u00f3 d\u1ea5u \U0001F600 {[(<>)]} 0123456789 ", i)
		if i%5 == 4 {
			long.WriteByte('\n')
		}
	}
	for _, want := range []string{"a", "Hello", "Xin ch\u00e0o th\u1ebf gi\u1edbi", strings.Repeat("0123456789", 60), long.String()} {
		for range 3 {
			key(KeyChord{Key: "home", Mods: ModCtrl})
			key(KeyChord{Key: "end", Mods: ModCtrl | ModShift})
			key(KeyChord{Key: "delete"})
			if left := editorText(t); left != "" {
				t.Fatalf("the editor still holds %d characters", len([]rune(left)))
			}
			started := time.Now()
			for i, line := range strings.Split(want, "\n") {
				if i > 0 {
					key(KeyChord{Key: "enter"})
				}
				if line == "" {
					continue
				}
				if err := d.Type(ctx, line, 0); err != nil {
					t.Fatal(err)
				}
			}
			took, got := time.Since(started), editorText(t)
			t.Logf("%4d characters in %v, %d there", len([]rune(want)), took.Round(time.Millisecond), len([]rune(got)))
			if got != want {
				time.Sleep(time.Second)
				t.Errorf("not all was there at once; after a second %d of %d characters", len([]rune(editorText(t))), len([]rune(want)))
			}
		}
	}
	key(KeyChord{Key: "home", Mods: ModCtrl})
	key(KeyChord{Key: "end", Mods: ModCtrl | ModShift})
	key(KeyChord{Key: "delete"})
}
