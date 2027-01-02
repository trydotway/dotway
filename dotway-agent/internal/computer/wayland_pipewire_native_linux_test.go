//go:build linux && !android && cgo && pipewire

package computer

import (
	"context"
	"errors"
	"image"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// These tests read from a running PipeWire daemon that carries synthetic video
// sources only (scripts/qa/wayland-rc32). They cover the frame reader, not the
// consent dialog: that needs the portal of a real desktop and its owner.
func nativePipeWire(t *testing.T, node uint32, limit time.Duration) (*image.RGBA, error) {
	t.Helper()
	socket := os.Getenv("DOTWAY_PIPEWIRE_TEST_SOCKET")
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	remote, err := conn.File()
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	img, err := newWaylandPipeWireFrameSource().ReadFrame(ctx, remote, []waylandScreenCastStream{{NodeID: node}})
	if err != nil {
		return nil, err
	}
	return img.(*image.RGBA), nil
}

func nativeNode(t *testing.T, name string) uint32 {
	t.Helper()
	raw := os.Getenv(name)
	if raw == "" {
		t.Skip("set " + name + " for a synthetic PipeWire source")
	}
	node, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	return uint32(node)
}

func TestPipeWireNativeReadsTheGrantedNode(t *testing.T) {
	node := nativeNode(t, "DOTWAY_PIPEWIRE_TEST_NODE")
	for range 3 {
		img, err := nativePipeWire(t, node, 8*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if img.Rect.Dx() != 64 || img.Rect.Dy() != 48 {
			t.Fatalf("size=%v", img.Rect)
		}
		if c := img.RGBAAt(0, 0); c.R != 3 || c.G != 2 || c.B != 1 || c.A != 255 {
			t.Fatalf("corner=%v", c)
		}
		if c := img.RGBAAt(40, 30); c.R != 200 || c.G != 100 || c.B != 50 || c.A != 255 {
			t.Fatalf("read another source: %v", c)
		}
	}
}

func TestPipeWireNativeNeverFallsBackToAnotherSource(t *testing.T) {
	nativeNode(t, "DOTWAY_PIPEWIRE_TEST_NODE")
	if img, err := nativePipeWire(t, 4_000_000, 4*time.Second); err == nil {
		t.Fatalf("a missing node gave a picture of another source: %v", img.RGBAAt(40, 30))
	}
}

// TestPipeWireNativeCompositor stores one frame of a throwaway compositor.
func TestPipeWireNativeCompositor(t *testing.T) {
	node := nativeNode(t, "DOTWAY_PIPEWIRE_TEST_MONITOR_NODE")
	begin := time.Now()
	img, err := nativePipeWire(t, node, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	first, varied := img.RGBAAt(0, 0), false
	for i := 0; i < len(img.Pix) && !varied; i += 4 {
		varied = img.Pix[i] != first.R || img.Pix[i+1] != first.G || img.Pix[i+2] != first.B
	}
	t.Logf("size=%v varied=%v took=%s", img.Rect, varied, time.Since(begin).Round(time.Millisecond))
	if !varied {
		t.Fatal("the compositor frame has one colour only")
	}
	if path := os.Getenv("DOTWAY_PIPEWIRE_TEST_PNG"); path != "" {
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err := png.Encode(file, img); err != nil {
			t.Fatal(err)
		}
	}
}

// nativeLook saves what the compositor shows, and returns it.
func nativeLook(t *testing.T, node uint32, path string) image.Image {
	var img image.Image
	err := errors.New("no picture")
	for try := 0; try < 4 && err != nil; try++ {
		// The recording of this test lives on between two looks, and PipeWire
		// sometimes hands a reader that comes back a buffer without memory.
		if img, err = nativePipeWire(t, node, 8*time.Second); err != nil {
			time.Sleep(200 * time.Millisecond)
		}
	}
	if err != nil {
		t.Error(err)
		return nil
	}
	file, err := os.Create(path)
	if err != nil {
		t.Error(err)
		return nil
	}
	defer file.Close()
	if err := png.Encode(file, img); err != nil {
		t.Error(err)
	}
	return img
}

// nativeChange is the share of the middle of the display that looks different.
func nativeChange(a, b image.Image) float64 {
	if a == nil || b == nil || a.Bounds() != b.Bounds() {
		return 1
	}
	middle := a.Bounds().Inset(a.Bounds().Dy() / 8)
	n, changed := 0, 0
	for y := middle.Min.Y; y < middle.Max.Y; y += 3 {
		for x := middle.Min.X; x < middle.Max.X; x += 3 {
			n++
			if a.At(x, y) != b.At(x, y) {
				changed++
			}
		}
	}
	return float64(changed) / float64(n)
}

// TestWaylandNativeInputDialog opens the real dialogs of the portal for input
// and for one window, and answers none. They must open with what was asked, and
// leave nothing behind when they expire.
func TestWaylandNativeInputDialog(t *testing.T) {
	node := nativeNode(t, "DOTWAY_PIPEWIRE_TEST_MONITOR_NODE")
	dir := os.Getenv("DOTWAY_WAYLAND_TEST_DIALOG_DIR")
	if dir == "" {
		t.Skip("set DOTWAY_WAYLAND_TEST_DIALOG_DIR in the throwaway GNOME")
	}
	portal, err := dbus.SessionBus()
	if err != nil {
		t.Fatal(err)
	}
	before := nativeLook(t, node, dir+"/dialog-before.png")
	for _, tc := range []struct {
		name    string
		devices InputDevices
	}{{"both", inputDevices}, {"mouse", InputPointer}, {"window", 0}} {
		owner := ScreenShareOwner{File: filepath.Join(t.TempDir(), "share.json"), Device: "device", Actor: "own-1", Window: tc.devices == 0}
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		open := make(chan image.Image, 1)
		go func() {
			time.Sleep(4 * time.Second)
			open <- nativeLook(t, node, dir+"/dialog-"+tc.name+".png")
		}()
		begin := time.Now()
		if tc.devices != 0 {
			_, err = askWaylandInput(ctx, portal, owner, tc.devices, alwaysUnlocked)
		} else {
			_, err = askWaylandShare(ctx, portal, owner, alwaysUnlocked)
		}
		cancel()
		if change := nativeChange(before, <-open); change < 0.2 {
			t.Errorf("%s: no dialog opened (%.2f)", tc.name, change)
		}
		// A portal that refuses the request answers at once.
		if took := time.Since(begin); !errors.Is(err, context.DeadlineExceeded) || took < 7*time.Second {
			t.Errorf("%s: after %s: %v", tc.name, took, err)
		}
		if _, err := os.Stat(owner.File); err == nil {
			t.Errorf("%s: a permission without an answer", tc.name)
		}
		time.Sleep(1500 * time.Millisecond)
		if change := nativeChange(before, nativeLook(t, node, dir+"/dialog-"+tc.name+"-closed.png")); change > 0.02 {
			t.Errorf("%s: the dialog is still there (%.2f)", tc.name, change)
		}
		var alive bool
		if err := portal.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, "org.freedesktop.impl.portal.desktop.gnome").Store(&alive); err != nil || !alive {
			t.Errorf("%s: the GNOME consent dialog service crashed (err=%v)", tc.name, err)
		}
		// GNOME itself leaves the session of a cancelled dialog open, and then
		// no badge could be answered any more.
		if open, err := mutterSessions(t.Context(), portal); err != nil || len(open) != 0 {
			t.Errorf("%s: remote desktop sessions left behind: %v %v", tc.name, open, err)
		}
	}
}

// TestWaylandNativeUnansweredDialog opens the real portal dialog of the
// throwaway GNOME and does not answer. The dialog must expire without a
// picture, and be gone afterwards.
func TestWaylandNativeUnansweredDialog(t *testing.T) {
	node := nativeNode(t, "DOTWAY_PIPEWIRE_TEST_MONITOR_NODE")
	dir := os.Getenv("DOTWAY_WAYLAND_TEST_DIALOG_DIR")
	if dir == "" {
		t.Skip("set DOTWAY_WAYLAND_TEST_DIALOG_DIR in the throwaway GNOME")
	}
	look := func(name string) { nativeLook(t, node, dir+"/"+name) }
	portal, err := dbus.SessionBus()
	if err != nil {
		t.Fatal(err)
	}
	// Twice: a dialog that expired must not spoil the next one.
	for _, name := range []string{"first", "second"} {
		seen := make(chan struct{})
		go func() {
			defer close(seen)
			time.Sleep(4 * time.Second)
			look(name + "-open.png")
		}()
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		img, err := captureWaylandScreenCastWith(ctx, portal, newWaylandPipeWireFrameSource())
		cancel()
		<-seen
		if img != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: img=%v err=%v", name, img, err)
		}
		time.Sleep(1500 * time.Millisecond)
		look(name + "-closed.png")
		var alive bool
		if err := portal.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, "org.freedesktop.impl.portal.desktop.gnome").Store(&alive); err != nil || !alive {
			t.Errorf("%s: the GNOME consent dialog service crashed (err=%v)", name, err)
		}
	}
}
