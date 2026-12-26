//go:build linux && !android

package computer

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestNativeControlsLinux reads and presses controls of a GTK program that is
// in front on the display of this process, for example obconf:
//
//	DOTWAY_NATIVE_CONTROLS="Mouse" go test -run TestNativeControlsLinux ./internal/computer
//
// The value is the name of a tab, a button or a list item to press.
func TestNativeControlsLinux(t *testing.T) {
	want := os.Getenv("DOTWAY_NATIVE_CONTROLS")
	if want == "" {
		t.Skip("set DOTWAY_NATIVE_CONTROLS on a display with a GTK program")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	w, err := x11{}.ActiveWindow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	all, err := x11{}.ControlsNamed(ctx, w, "")
	t.Logf("%q: %d controls in %v, %v", w.Title, len(all), time.Since(started).Round(time.Millisecond), err)
	if err != nil || len(all) == 0 {
		t.Fatal("no list")
	}
	for _, c := range all[:min(len(all), 40)] {
		t.Logf("%-12s %-40q %v", c.Role, c.Name, c.Bounds)
	}
	found, err := x11{}.ControlsNamed(ctx, w, strings.ToUpper(want))
	if err != nil || len(found) == 0 {
		t.Fatalf("%q was not found: %v", want, err)
	}
	how, err := x11{}.PressControl(ctx, w, found[0])
	t.Logf("%+v: %s %v", found[0], how, err)
	if err != nil {
		t.Fatal(err)
	}
}
