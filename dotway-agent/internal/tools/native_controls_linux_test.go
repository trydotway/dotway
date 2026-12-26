//go:build linux && !android

package tools

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
)

// TestNativeControlsLinux works in obconf, the settings of openbox, which has
// to be in front on the display of this process. It changes no setting and
// closes the program at the end.
//
//	DOTWAY_NATIVE_CONTROLS=1 go test -run TestNativeControlsLinux ./internal/tools
func TestNativeControlsLinux(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_CONTROLS") != "1" {
		t.Skip("set DOTWAY_NATIVE_CONTROLS=1 on a display of its own with obconf in front")
	}
	v := &visionRuntime{backend: computer.New(), scopes: deviceGrant{}}
	run := func(look string, actions ...any) (map[string]any, []map[string]any) {
		t.Helper()
		_, state, receipts := runV2(t, v, map[string]any{"contract": 2, "timeout_ms": 15000, "actions": actions, "observe": map[string]any{"mode": look}})
		for i, r := range receipts {
			t.Logf("%d %v %v %v ms %v %v %v", i+1, r["type"], r["phase"], r["duration_ms"], r["target"], r["code"], r["message"])
		}
		if state["status"] != "ready" {
			t.Fatalf("%v", state)
		}
		return state, receipts
	}
	state, _ := run("controls", map[string]any{"type": "click", "text": "Mouse"}, map[string]any{"type": "wait_for", "condition": map[string]any{"text_visible": "Focus windows when the mouse pointer moves over them"}})
	list := state["controls"].(string)
	t.Log("\n" + list)
	number := 0
	for _, line := range strings.Split(list, "\n") {
		if first, found := strings.CutSuffix(line, " button Close"); found {
			number, _ = strconv.Atoi(first)
		}
	}
	if number == 0 {
		t.Fatal("the list has no button to close")
	}
	run("window", map[string]any{"type": "click", "text": "Desktops"}, map[string]any{"type": "wait_for", "condition": map[string]any{"text_visible": "Number of desktops"}})
	_, receipts := run("none", map[string]any{"type": "press", "control": number})
	if receipts[0]["pressed"] != "click" {
		t.Fatalf("%v", receipts[0])
	}
}
