package computer

import (
	"image"
	"os"
	"testing"
)

// TestNativeShellLayers is read-only: it lists the visible windows from front
// to back and whether each can be drawn alone.
//
//	DOTWAY_NATIVE_SHELL_LAYERS=1 computer.test.exe -test.run TestNativeShellLayers -test.v
func TestNativeShellLayers(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_SHELL_LAYERS") != "1" {
		t.Skip("set DOTWAY_NATIVE_SHELL_LAYERS=1 for the read-only list")
	}
	end, err := beginWindows(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	stack, err := windowsStack()
	if err != nil {
		t.Fatal(err)
	}
	region := virtualWindowsBounds()
	kept := map[uintptr]bool{}
	for _, item := range visibleWindowsLayers(stack, region) {
		kept[item.hwnd] = true
	}
	for _, item := range stack {
		w := item.window
		rect := image.Rect(w.X, w.Y, w.X+w.Width, w.Y+w.Height)
		style, _, _ := getWindowLongPtr.Call(item.hwnd, ^uintptr(19))
		_, printed := printScopedWindow(item, rect)
		t.Logf("layer=%v shell=%v control=%v refusal=%q cloaked=%v ex=%x %s %s %v print=%v", kept[item.hwnd], w.ShellSurface, w.Controllable, w.Refusal,
			cloaked(item.hwnd), style, w.ProcessName, windowsClassName(item.hwnd), rect, printed)
	}
}
