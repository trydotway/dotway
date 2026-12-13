package computer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

var captureDiagDwmFlush = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmFlush")

// TestNativeScopedCaptureDiagnostic (T1324) compares both supported capture
// probes used to diagnose Excel: PrintWindow with the de-facto
// PW_RENDERFULLCONTENT flag and the documented default whole-window mode.
// It compares each render with the pixels on screen for one window. It is
// opt-in and read-only: it sends no input and reads screen pixels only when
// no other top-level window overlaps the target, so no foreign pixels are
// captured. Run in an authorized idle window:
//
//	DOTWAY_CAPTURE_DIAG_TITLE="Book9 - Excel" DOTWAY_CAPTURE_DIAG_DIR=C:\path \
//	  go test ./internal/computer -run TestNativeScopedCaptureDiagnostic -v
func TestNativeScopedCaptureDiagnostic(t *testing.T) {
	title := os.Getenv("DOTWAY_CAPTURE_DIAG_TITLE")
	dir := os.Getenv("DOTWAY_CAPTURE_DIAG_DIR")
	if title == "" || dir == "" {
		t.Skip("set DOTWAY_CAPTURE_DIAG_TITLE and DOTWAY_CAPTURE_DIAG_DIR to run")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	end, err := beginWindows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	stack, err := windowsStack()
	if err != nil {
		t.Fatal(err)
	}
	target := -1
	for i, item := range stack {
		w, err := describeWindowsWindow(item.hwnd, true)
		if err == nil && strings.EqualFold(w.Title, title) {
			target = i
			break
		}
	}
	if target < 0 {
		t.Fatalf("no visible window titled %q", title)
	}
	item := stack[target]
	rect := image.Rect(item.window.X, item.window.Y, item.window.X+item.window.Width, item.window.Y+item.window.Height)
	visible := rect.Intersect(virtualWindowsBounds())
	modes := []struct {
		name  string
		flags uintptr
	}{
		{name: "renderfull", flags: printWindowRenderFullContent},
		{name: "default", flags: printWindowDefault},
	}
	for _, mode := range modes {
		for i := 0; i < 3; i++ {
			if hr, _, _ := captureDiagDwmFlush.Call(); hr != 0 {
				t.Logf("DwmFlush before %s sample %d returned HRESULT 0x%x", mode.name, i, hr)
			}
			started := time.Now()
			printed, err := printScopedWindowFlags(item, rect, mode.flags)
			if err != nil {
				t.Fatalf("PrintWindow %s: %v", mode.name, err)
			}
			t.Logf("sample %d PrintWindow %s %v hash %s", i, mode.name, time.Since(started).Round(time.Millisecond), diagHash(printed))
			save(t, filepath.Join(dir, "printwindow-"+mode.name+"-"+string(rune('0'+i))+".png"), printed)
			time.Sleep(300 * time.Millisecond)
		}
	}
	if wgcEnabled() {
		for i := 0; i < 3; i++ {
			started := time.Now()
			captured, err := captureScopedWindowWGC(ctx, item, rect)
			if err != nil {
				t.Fatalf("WGC sample %d: %v", i, err)
			}
			t.Logf("sample %d WGC %v hash %s", i, time.Since(started).Round(time.Millisecond), diagHash(captured))
			save(t, filepath.Join(dir, "wgc-"+string(rune('0'+i))+".png"), captured)
			time.Sleep(300 * time.Millisecond)
		}
	}
	for _, above := range stack[:target] {
		r := image.Rect(above.window.X, above.window.Y, above.window.X+above.window.Width, above.window.Y+above.window.Height)
		if r.Overlaps(visible) {
			t.Logf("screen comparison skipped: a window above overlaps the target (%dx%d at %d,%d)", r.Dx(), r.Dy(), r.Min.X, r.Min.Y)
			return
		}
	}
	screen, err := captureWindows(ctx, &visible, true)
	if err != nil {
		t.Fatalf("screen capture: %v", err)
	}
	after, err := windowsStack()
	if err != nil || !sameWindowsStack(stack, after) {
		t.Fatal("window stack changed during the screen read; discarding it")
	}
	save(t, filepath.Join(dir, "screen.png"), screen)
	offset := visible.Min.Sub(rect.Min)
	for _, mode := range modes {
		printed, err := printScopedWindowFlags(item, rect, mode.flags)
		if err != nil {
			t.Fatalf("PrintWindow %s comparison: %v", mode.name, err)
		}
		differ, total := diagPixelDifference(screen, printed, visible.Size(), offset)
		t.Logf("PrintWindow %s vs screen: %d of %d sampled pixels differ (%.1f%%)", mode.name, differ, total, 100*float64(differ)/float64(max(total, 1)))
	}
	if wgcEnabled() {
		captured, err := captureScopedWindowWGC(ctx, item, rect)
		if err != nil {
			t.Fatalf("WGC comparison: %v", err)
		}
		differ, total := diagPixelDifference(screen, captured, visible.Size(), offset)
		t.Logf("WGC vs screen: %d of %d sampled pixels differ (%.1f%%)", differ, total, 100*float64(differ)/float64(max(total, 1)))
	}
}

func diagPixelDifference(screen, printed image.Image, size, offset image.Point) (differ, total int) {
	for y := 0; y < size.Y; y += 2 {
		for x := 0; x < size.X; x += 2 {
			a := screen.At(screen.Bounds().Min.X+x, screen.Bounds().Min.Y+y)
			b := printed.At(printed.Bounds().Min.X+x+offset.X, printed.Bounds().Min.Y+y+offset.Y)
			ar, ag, ab, _ := a.RGBA()
			br, bg, bb, _ := b.RGBA()
			total++
			if diag8(ar, br) || diag8(ag, bg) || diag8(ab, bb) {
				differ++
			}
		}
	}
	return differ, total
}

func diag8(a, b uint32) bool {
	d := int(a>>8) - int(b>>8)
	return d > 24 || d < -24
}

func diagHash(img image.Image) string {
	h := sha256.New()
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y += 4 {
		for x := b.Min.X; x < b.Max.X; x += 4 {
			r, g, bl, _ := img.At(x, y).RGBA()
			h.Write([]byte{byte(r >> 8), byte(g >> 8), byte(bl >> 8)})
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

func save(t *testing.T, path string, img image.Image) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}
