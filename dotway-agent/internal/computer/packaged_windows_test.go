package computer

import (
	"context"
	"errors"
	"image"
	"image/color"
	"os"
	"testing"
	"time"
)

func packagedHandle(t *testing.T, app string) uintptr {
	id, _ := packagedAppLookup(context.Background(), app)
	open, err := packagedWindows(context.Background(), id)
	if err != nil || len(open) != 1 {
		t.Fatalf("%d windows, %v", len(open), err)
	}
	return open[0].hwnd
}

// TestNativePackagedApp opens the app named in DOTWAY_NATIVE_PACKAGED on this
// desktop, finds it again and closes it. It must not be open yet.
func TestNativePackagedApp(t *testing.T) {
	app := os.Getenv("DOTWAY_NATIVE_PACKAGED")
	if app == "" {
		t.Skip("set DOTWAY_NATIVE_PACKAGED to a packaged app that is closed, for example Calculator")
	}
	d := winDesktop{}
	allow := func(w Window) error {
		if !w.Controllable {
			return ErrUncontrollableWindow
		}
		return nil
	}
	open := func(launch bool) (Window, bool, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		started := time.Now()
		w, launched, err := d.OpenPackaged(ctx, app, launch, allow)
		t.Logf("launch=%v launched=%v %q %s in %v: %v", launch, launched, w.Title, w.ProcessName, time.Since(started).Round(time.Millisecond), err)
		return w, launched, err
	}
	if _, launched, err := open(false); launched || !errors.Is(err, ErrAppNotFound) {
		t.Fatal("it is open already, or activate launched it")
	}
	first, launched, err := open(true)
	defer func() {
		id, _ := packagedAppLookup(context.Background(), app)
		windows, _ := packagedWindows(context.Background(), id)
		for _, w := range windows {
			user32.NewProc("PostMessageW").Call(w.hwnd, 0x10, 0, 0) // WM_CLOSE
		}
	}()
	if err != nil || !launched {
		t.Fatal("not opened")
	}
	if class := windowsClassName(packagedHandle(t, app)); class == "ApplicationFrameWindow" {
		center := image.Pt(first.X+first.Width/2, first.Y+first.Height*3/4)
		hit, err := d.WindowAt(context.Background(), center)
		if err != nil || hit.WindowID != first.WindowID {
			t.Errorf("the content does not count as part of the app: %+v %v", hit, err)
		}
		region := image.Rect(first.X, first.Y, first.X+first.Width, first.Y+first.Height).Intersect(virtualWindowsBounds())
		img, err := d.CaptureScoped(context.Background(), region, func(w Window) bool { return w.WindowID == first.WindowID || w.ProcessName == "CalculatorApp.exe" })
		if err != nil {
			t.Fatal(err)
		}
		colors := map[color.Color]bool{}
		for y := region.Dy() / 2; y < region.Dy()*9/10; y += 5 {
			for x := region.Dx() / 10; x < region.Dx()*9/10; x += 5 {
				colors[img.At(img.Bounds().Min.X+x, img.Bounds().Min.Y+y)] = true
			}
		}
		if t.Logf("%d colors", len(colors)); len(colors) < 5 {
			t.Error("the picture of the content is empty")
		}
	}
	again, launched, err := open(true)
	if err != nil || launched || again.WindowID != first.WindowID {
		t.Fatal("not found again")
	}
}
