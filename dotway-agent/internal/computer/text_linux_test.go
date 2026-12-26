//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jezek/xgb/xproto"
)

const vietnameseText = "Đặt lịch họp Ưu tiên: “Nguyễn Thị Hường” — 9h30 ở Quận 5, phí 1.250.000 ₫"

// every accented Vietnamese letter, more than one keyboard map can hold
const vietnameseLetters = "áàảãạăắằẳẵặâấầẩẫậđéèẻẽẹêếềểễệíìỉĩịóòỏõọôốồổỗộơớờởỡợúùủũụưứừửữựýỳỷỹỵ" +
	"ÁÀẢÃẠĂẮẰẲẴẶÂẤẦẨẪẬĐÉÈẺẼẸÊẾỀỂỄỆÍÌỈĨỊÓÒỎÕỌÔỐỒỔỖỘƠỚỜỞỠỢÚÙỦŨỤƯỨỪỬỮỰÝỲỶỸỴ"

func keyboardMap(t *testing.T, x *xClient) []xproto.Keysym {
	t.Helper()
	first, last := x.setup.MinKeycode, x.setup.MaxKeycode
	reply, err := xproto.GetKeyboardMapping(x.conn, first, byte(int(last)-int(first)+1)).Reply()
	if err != nil {
		t.Fatal(err)
	}
	var out []xproto.Keysym
	perKey := int(reply.KeysymsPerKeycode)
	for i := 0; i < len(reply.Keysyms); i += perKey { // the column count may change
		row := make([]xproto.Keysym, 16)
		copy(row, reply.Keysyms[i:i+perKey])
		out = append(out, row...)
	}
	return out
}

// textReader behaves like an ordinary X client: it reads the keyboard map again
// when told that it changed, and translates each key with the map it has.
type textReader struct {
	x    *xClient
	mu   sync.Mutex
	text []rune
	err  error
}

func newTextReader(t *testing.T) *textReader {
	t.Helper()
	x, err := openX(context.WithoutCancel(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(x.close)
	fixtureWindow(t, x)
	r := &textReader{x: x}
	first, count := x.setup.MinKeycode, byte(int(x.setup.MaxKeycode)-int(x.setup.MinKeycode)+1)
	read := func() (*xproto.GetKeyboardMappingReply, error) {
		return xproto.GetKeyboardMapping(x.conn, first, count).Reply()
	}
	mapping, err := read()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			event, err := x.conn.WaitForEvent()
			if event == nil && err == nil {
				return
			}
			r.mu.Lock()
			switch event := event.(type) {
			case xproto.MappingNotifyEvent:
				mapping, r.err = read()
			case xproto.KeyPressEvent:
				row := mapping.Keysyms[(int(event.Detail)-int(first))*int(mapping.KeysymsPerKeycode):]
				symbol := row[0]
				if event.State&xproto.ModMaskShift != 0 {
					symbol = row[1]
				}
				switch {
				case symbol == 0xffe1 || symbol == 0xffe2: // Shift itself
				case symbol == 0xff0d:
					r.text = append(r.text, '\n')
				case symbol == 0xff09:
					r.text = append(r.text, '\t')
				case symbol&0xff000000 == 0x01000000:
					r.text = append(r.text, rune(symbol&0xffffff))
				default:
					r.text = append(r.text, rune(symbol))
				}
			}
			r.mu.Unlock()
		}
	}()
	return r
}

func (r *textReader) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return string(r.text)
}

func (r *textReader) waitFor(want string) string {
	for range 100 {
		if r.String() == want {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return r.String()
}

func TestX11TypesTextThatIsNotOnTheLayout(t *testing.T) {
	for name, text := range map[string]string{
		"vietnamese":    vietnameseText,
		"decomposed":    "Tie\u0302\u0301ng Vie\u0323\u0302t",
		"all letters":   vietnameseLetters + vietnameseLetters,
		"other scripts": "Привет 日本語 한국어 €100 😀\n\tok",
		"capital alone": "Đ",
		"layout only":   "Hello, World! 123",
	} {
		t.Run(name, func(t *testing.T) {
			xvfbFixture(t)
			r := newTextReader(t)
			before := keyboardMap(t, r.x)
			started := time.Now()
			if err := New().Type(t.Context(), text, 0); err != nil {
				t.Fatal(err)
			}
			t.Logf("%d characters in %v", len([]rune(text)), time.Since(started).Round(time.Millisecond))
			if got := r.waitFor(text); got != text {
				t.Errorf("received %q, want %q", got, text)
			}
			if !slices.Equal(keyboardMap(t, r.x), before) {
				t.Error("the keyboard map was not restored")
			}
		})
	}
}

func TestX11TextIsRefusedBeforeAnyInput(t *testing.T) {
	xvfbFixture(t)
	r := newTextReader(t)
	before := keyboardMap(t, r.x)
	for name, text := range map[string]string{
		"bell": "ok\x07", "backspace": "ế\b", "escape": "ế\x1b[A", "delete": "ế\x7f",
		"direction override": "ế\u202e", "zero width": "ế\u200b", "invalid UTF-8": "ế\xff",
	} {
		if err := New().Type(t.Context(), text, 0); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if got := r.String(); got != "" || !slices.Equal(keyboardMap(t, r.x), before) {
		t.Fatalf("refused text had an effect: %q", got)
	}
}

// Local Stop and a cancelled call end the context. No key may follow, and the
// map must be back when Type returns.
func TestX11KeyboardMapIsRestoredAfterCancel(t *testing.T) {
	xvfbFixture(t)
	r := newTextReader(t)
	before := keyboardMap(t, r.x)
	for _, after := range []time.Duration{0, 30 * time.Millisecond, 150 * time.Millisecond} {
		ctx, cancel := context.WithTimeout(t.Context(), after)
		had := len([]rune(r.String()))
		err := New().Type(ctx, vietnameseLetters, 20*time.Millisecond)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("cancelled after %v: %v", after, err)
		}
		if !slices.Equal(keyboardMap(t, r.x), before) {
			t.Fatalf("cancelled after %v: the keyboard map was not restored", after)
		}
		typed := []rune(r.String())[had:]
		if len(typed) > 10 || !strings.HasPrefix(vietnameseLetters, string(typed)) {
			t.Fatalf("cancelled after %v: received %q", after, string(typed))
		}
		t.Logf("cancelled after %v: %d characters", after, len(typed))
	}
}

func TestX11KeyboardMapIsRestoredAfterAnError(t *testing.T) {
	xvfbFixture(t)
	x, err := openInput(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	before := keyboardMap(t, x)
	layout, err := x.layout()
	if err != nil {
		t.Fatal(err)
	}
	runs, err := layout.plan("ế")
	if err != nil {
		t.Fatal(err)
	}
	runs[0].keys = append(runs[0].keys, xKey{code: 1}) // the server refuses keycodes below 8
	if err := x.typeRun(t.Context(), layout, runs[0], 0); err == nil {
		t.Fatal("an impossible key was accepted")
	}
	if !slices.Equal(keyboardMap(t, x), before) {
		t.Fatal("the keyboard map was not restored")
	}
}

// Somebody may switch the layout while text is typed. Their change wins.
func TestX11RestoreKeepsForeignChanges(t *testing.T) {
	xvfbFixture(t)
	x, err := openInput(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	layout, err := x.layout()
	if err != nil {
		t.Fatal(err)
	}
	if len(layout.spare) < 2 {
		t.Skip("the fixture has no spare keycodes")
	}
	restore, err := x.borrow(layout, []xproto.Keysym{keySymbol('ế'), keySymbol('ộ')})
	if err != nil {
		t.Fatal(err)
	}
	foreign := make([]xproto.Keysym, layout.perKey)
	foreign[0] = 'z'
	code := xproto.Keycode(layout.spare[0])
	if err := xproto.ChangeKeyboardMappingChecked(x.conn, 1, code, byte(layout.perKey), foreign).Check(); err != nil {
		t.Fatal(err)
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	for i, want := range []xproto.Keysym{'z', 0} {
		row, err := xproto.GetKeyboardMapping(x.conn, xproto.Keycode(layout.spare[i]), 1).Reply()
		if err != nil || row.Keysyms[0] != want {
			t.Fatalf("keycode %d = %v, %v, want %#x", layout.spare[i], row, err, want)
		}
	}
}

func TestX11LayoutPlanSplitsLongAlphabets(t *testing.T) {
	l := xLayout{keys: map[xproto.Keysym]xKey{'a': {code: 38}}, shift: 50, spare: []byte{200, 201}, perKey: 2}
	runs, err := l.plan("aếộaếđựữ")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || len(runs[0].borrowed) != 4 || len(runs[1].borrowed) != 1 || len(runs[0].keys)+len(runs[1].keys) != 8 {
		t.Fatalf("runs = %+v", runs)
	}
	l.spare = nil
	if _, err := l.plan("aế"); err == nil {
		t.Fatal("a layout without spare keycodes must refuse the text")
	}
	if runs, err := l.plan("aa"); err != nil || len(runs) != 1 {
		t.Fatalf("layout text: %v, %v", runs, err)
	}
}

// xterm is a real toolkit-free client with its own keyboard handling.
func TestX11TypesVietnameseIntoXterm(t *testing.T) {
	xvfbFixture(t)
	xterm, err := exec.LookPath("xterm")
	if err != nil {
		t.Skip("xterm is not installed")
	}
	out := filepath.Join(t.TempDir(), "typed.txt")
	cmd := exec.Command(xterm, "-u8", "-e", "sh", "-c", `stty -echo; cat > "$0"`, out)
	cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	x, err := openX(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	before := keyboardMap(t, x)
	focused := false
	for range 200 {
		tree, err := xproto.QueryTree(x.conn, x.root).Reply()
		if err != nil {
			t.Fatal(err)
		}
		if _, statErr := os.Stat(out); statErr == nil && len(tree.Children) != 0 {
			top := tree.Children[len(tree.Children)-1]
			if xproto.SetInputFocusChecked(x.conn, xproto.InputFocusParent, top, 0).Check() == nil {
				focused = true
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !focused {
		t.Fatal("xterm did not start")
	}
	time.Sleep(200 * time.Millisecond)
	want := vietnameseText + "\n" + vietnameseLetters + "\n"
	if err := New().Type(t.Context(), want, 0); err != nil {
		t.Fatal(err)
	}
	var got []byte
	for range 100 {
		if got, _ = os.ReadFile(out); string(got) == want {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if string(got) != want {
		t.Errorf("xterm received %q, want %q", got, want)
	}
	if !slices.Equal(keyboardMap(t, x), before) {
		t.Error("the keyboard map was not restored")
	}
}
