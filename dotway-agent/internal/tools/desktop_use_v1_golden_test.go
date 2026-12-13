package tools

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// v1 golden fixtures freeze the contract-1 (protocol 013.1) desktop_use
// response shape. Volatile values and the additive Spec006 coordinate_space
// field are removed before comparison. Regenerate only from the parent
// baseline with DOTWAY_UPDATE_GOLDEN=1.
func normalizeV1(t *testing.T, state map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	var strip func(any)
	strip = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for _, k := range []string{"duration_ms", "captured_at", "hash", "age_ms", "coordinate_space"} {
				delete(x, k)
			}
			for _, child := range x {
				strip(child)
			}
		case []any:
			for _, child := range x {
				strip(child)
			}
		}
	}
	strip(generic)
	out, err := json.MarshalIndent(generic, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(out, '\n')
}

func checkV1Golden(t *testing.T, name string, state map[string]any) {
	t.Helper()
	got := normalizeV1(t, state)
	path := filepath.Join("testdata", "desktop_use_v1", name+".json")
	if os.Getenv("DOTWAY_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("missing v1 golden %s: %v", path, err)
	}
	// Git may check text fixtures out as CRLF on Windows. The frozen wire JSON is
	// compared after repository line-ending normalization; JSON bytes otherwise stay exact.
	want = bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n"))
	if string(want) != string(got) {
		t.Fatalf("v1 desktop_use contract changed for %s\nwant:\n%s\ngot:\n%s", name, want, got)
	}
}

func TestDesktopUseV1GoldenReady(t *testing.T) {
	f := newGuardedDesktopFixture()
	v := &visionRuntime{backend: f}
	_, state := desktopUseState(t, v, t.Context(), map[string]any{"actions": []any{
		map[string]any{"type": "wait", "expect_title": "fixture"}, clickAction(), typeAction(), map[string]any{"type": "observe"},
	}})
	checkV1Golden(t, "ready", state)
}

func TestDesktopUseV1GoldenFocusDrift(t *testing.T) {
	f := newGuardedDesktopFixture()
	f.onClick = func() { f.window.Title = "other application" }
	v := &visionRuntime{backend: f}
	_, state := desktopUseState(t, v, t.Context(), map[string]any{"actions": []any{clickAction(), typeAction()}})
	checkV1Golden(t, "focus_drift", state)
}

func TestDesktopUseV1GoldenOutsideWindow(t *testing.T) {
	f := newGuardedDesktopFixture()
	v := &visionRuntime{backend: f}
	_, state := desktopUseState(t, v, t.Context(), map[string]any{"actions": []any{map[string]any{"type": "click", "x": 30, "y": 2}}})
	checkV1Golden(t, "outside_window", state)
}
