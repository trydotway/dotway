package tools

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"dotway.dev/agent/internal/computer"
)

// TestNativeStoreApp works in Calculator, a Store app: its window belongs to
// the frame host of Windows and the buttons to another process. It sends real
// input, so it runs only when asked for, on a desktop nobody uses. Words are
// those of an English Windows. Calculator stays open.
//
//	DOTWAY_NATIVE_STORE_APP=1 DOTWAY_EVIDENCE_DIR=<dir> go test -run TestNativeStoreApp ./internal/tools/
func TestNativeStoreApp(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_STORE_APP") != "1" {
		t.Skip("set DOTWAY_NATIVE_STORE_APP=1 on an idle interactive Windows desktop")
	}
	v := &visionRuntime{backend: computer.New(), scopes: deviceGrant{}}
	look := map[string]any{"mode": "window", "max_edge": 700}
	run := func(name string, actions ...any) map[string]any {
		t.Helper()
		args := map[string]any{"contract": 2, "timeout_ms": 25000, "actions": actions, "observe": look}
		response, state, receipts := runV2(t, v, args)
		for i, r := range receipts {
			t.Logf("%s %d %v %v %v ms %v %v", name, i+1, r["type"], r["phase"], r["duration_ms"], r["code"], r["message"])
		}
		for _, block := range response["content"].([]any) {
			if b := block.(map[string]any); b["type"] == "image" && os.Getenv("DOTWAY_EVIDENCE_DIR") != "" {
				raw, _ := base64.StdEncoding.DecodeString(b["data"].(string))
				if err := os.WriteFile(filepath.Join(os.Getenv("DOTWAY_EVIDENCE_DIR"), name+".jpg"), raw, 0o600); err != nil {
					t.Error(err)
				}
			}
		}
		if state["status"] != "ready" {
			raw, _ := json.Marshal(state)
			t.Fatalf("%s: %s", name, raw)
		}
		return state
	}
	press := func(names ...string) (actions []any) {
		for _, name := range names {
			actions = append(actions, map[string]any{"type": "click", "text": name})
		}
		return actions
	}
	shown := func(text string) any {
		return map[string]any{"type": "wait_for", "condition": map[string]any{"text_visible": text}, "timeout_ms": 4000}
	}
	open := map[string]any{"type": "open", "app": "Calculator", "expect_title": "Calculator"}
	run("mouse", append(append([]any{open}, press("Clear", "One", "Two", "Multiply by", "Three", "Four", "Equals")...), shown("Display is 408"))...)
	run("keyboard", map[string]any{"type": "activate", "app": "Calculator"}, map[string]any{"type": "key", "keys": "escape"},
		map[string]any{"type": "type", "text": "56*78", "commit": "enter"}, shown("Display is 4,368"))

	// The same without a picture and without the pointer.
	look = map[string]any{"mode": "controls"}
	list, _ := run("list", map[string]any{"type": "activate", "app": "Calculator"})["controls"].(string)
	t.Log("\n" + list)
	number := func(name string) map[string]any {
		for _, line := range strings.Split(list, "\n") {
			if first, found := strings.CutSuffix(line, " button "+name); found {
				n, _ := strconv.Atoi(first)
				return map[string]any{"type": "press", "control": n}
			}
		}
		t.Fatalf("%s is not in the list", name)
		return nil
	}
	before := pointer()
	run("press", number("Clear"), number("Nine"), number("Plus"), number("Seven"), number("Equals"), shown("Display is 16"))
	if after := pointer(); after != before {
		t.Errorf("the pointer moved from %v to %v", before, after)
	}
}

func pointer() (p struct{ X, Y int32 }) {
	windows.NewLazySystemDLL("user32.dll").NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&p)))
	return p
}

// TestNativeLongText types into DOTWAY_NATIVE_EDITOR, for example Notepad, that
// shows the empty file DOTWAY_NATIVE_LONG_TEXT, saves it and compares. The file
// name has to be in its title.
func TestNativeLongText(t *testing.T) {
	file := os.Getenv("DOTWAY_NATIVE_LONG_TEXT")
	if file == "" {
		t.Skip("set DOTWAY_NATIVE_LONG_TEXT to an empty file that the editor DOTWAY_NATIVE_EDITOR shows")
	}
	v := &visionRuntime{backend: computer.New(), scopes: deviceGrant{}}
	title := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	var text strings.Builder
	for i := 0; text.Len() < 3900; i++ {
		fmt.Fprintf(&text, "%03d The quick brown fox, aaa bbb ccc; ti\u1ebfng Vi\u1ec7t c\u00f3 d\u1ea5u {[(<>)]} 0123456789 ", i)
		if i%5 == 4 {
			text.WriteByte('\n')
		}
	}
	want := text.String()
	started := time.Now()
	_, state, receipts := runV2(t, v, map[string]any{"contract": 2, "timeout_ms": 30000, "observe": map[string]any{"mode": "none"}, "actions": []any{
		map[string]any{"type": "activate", "app": os.Getenv("DOTWAY_NATIVE_EDITOR")},
		map[string]any{"type": "wait_for", "condition": map[string]any{"title_contains": title}, "timeout_ms": 5000},
		map[string]any{"type": "type", "text": want},
		map[string]any{"type": "key", "keys": "ctrl+s"},
	}})
	t.Logf("%d characters in %v, %v", len([]rune(want)), time.Since(started).Round(time.Millisecond), receipts[2]["duration_ms"])
	if state["status"] != "ready" {
		t.Fatalf("%v", state)
	}
	time.Sleep(time.Second)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.ReplaceAll(strings.TrimPrefix(string(raw), "\ufeff"), "\r\n", "\n")
	if got != want {
		a, b := []rune(got), []rune(want)
		i := 0
		for i < min(len(a), len(b)) && a[i] == b[i] {
			i++
		}
		t.Errorf("%d characters arrived of %d, different from %d on: %q", len(a), len(b), i, string(a[max(0, i-10):min(len(a), i+30)]))
	}
}
