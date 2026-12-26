package computer

import (
	"image"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// TestNativeWindowInput draws a zigzag in the window whose title contains
// DOTWAY_NATIVE_WINDOW_INPUT, without the pointer and without focus. Only for
// a test window. DOTWAY_NATIVE_WINDOW_INPUT_PNG saves what the window shows.
func TestNativeWindowInput(t *testing.T) {
	title := os.Getenv("DOTWAY_NATIVE_WINDOW_INPUT")
	if title == "" {
		t.Skip("name a test window")
	}
	d := winDesktop{}
	list, err := d.ListWindows(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range list {
		if !strings.Contains(w.Title, title) {
			continue
		}
		release, locked := keepFront()
		release()
		var timeout uint32
		goldenSystemParametersInfo.Call(0x2000, 0, uintptr(unsafe.Pointer(&timeout)), 0) // SPI_GETFOREGROUNDLOCKTIMEOUT
		t.Logf("lock accepted: %v, foreground lock timeout: %d ms", locked, timeout)
		frontBefore, _, _ := foregroundWindow.Call()
		pointerBefore, _ := windowsPointer()
		at := func(x, y int) image.Point { return image.Pt(w.X+w.Width*x/100, w.Y+w.Height*y/100) }
		var points []image.Point
		for i := 0; i <= 40; i++ {
			y := 45
			if i%10 >= 5 {
				y = 65
			}
			points = append(points, at(25+i, y))
		}
		if err := d.Draw(WithWorkWindow(t.Context(), w.WindowID), points); err != nil {
			t.Fatal(err)
		}
		if err := d.Click(WithWorkWindow(t.Context(), w.WindowID), at(50, 80), "left", false); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		frontAfter, _, _ := foregroundWindow.Call()
		pointerAfter, _ := windowsPointer()
		t.Logf("window %q %v, front changed: %v, was in front: %v, pointer %v -> %v", w.Title, w.Bounds, frontBefore != frontAfter, w.WindowID == idInFront(frontBefore), pointerBefore, pointerAfter)
		if path := os.Getenv("DOTWAY_NATIVE_WINDOW_INPUT_PNG"); path != "" {
			img, err := d.CaptureScoped(WithWorkWindow(t.Context(), w.WindowID), image.Rect(w.X, w.Y, w.X+w.Width, w.Y+w.Height).Intersect(virtualWindowsBounds()), func(c Window) bool { return c.ScopeID == w.ScopeID })
			if err != nil {
				t.Fatal(err)
			}
			f, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := png.Encode(f, img); err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
		return
	}
	t.Fatalf("no window with %q", title)
}

func idInFront(hwnd uintptr) string {
	w, err := describeWindowsWindow(hwnd, false)
	if err != nil {
		return ""
	}
	return w.WindowID
}
