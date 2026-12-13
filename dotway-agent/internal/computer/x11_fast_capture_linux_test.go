//go:build linux && !android

package computer

import (
	"context"
	"encoding/binary"
	"image"
	"os"
	"testing"
	"time"

	"github.com/jezek/xgb/xproto"
)

func TestX11XShmCaptureAndXDamageSignal(t *testing.T) {
	xvfbFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	if !x.x11ShmSupported() {
		t.Fatal("Xvfb fixture does not expose MIT-SHM")
	}
	if !x.x11DamageSupported() {
		t.Fatal("Xvfb fixture does not expose XDamage")
	}
	captureBackend, damageSignal := (x11{}).CaptureFeatures(ctx)
	if captureBackend != "xshm" || damageSignal != "xdamage" {
		t.Fatalf("capture features=%q/%q want xshm/xdamage", captureBackend, damageSignal)
	}

	win := x11TestWindow(t, x, x.root, image.Rect(40, 40, 240, 160), 0x2244aa, "fast-capture")
	pidAtom, err := x.atom("_NET_WM_PID", false)
	if err != nil {
		t.Fatal(err)
	}
	var pid [4]byte
	binary.LittleEndian.PutUint32(pid[:], uint32(os.Getpid()))
	if err := xproto.ChangePropertyChecked(x.conn, xproto.PropModeReplace, win, pidAtom, xproto.AtomCardinal, 32, 1, pid[:]).Check(); err != nil {
		t.Fatal(err)
	}
	if err := xproto.SetInputFocusChecked(x.conn, xproto.InputFocusPointerRoot, win, xproto.TimeCurrentTime).Check(); err != nil {
		t.Fatal(err)
	}
	// Round-trip so mapping/focus/property updates are visible to the watcher.
	if _, err := xproto.GetInputFocus(x.conn).Reply(); err != nil {
		t.Fatal(err)
	}

	direct, directErr := x.x11ShmImage(ctx, xproto.Drawable(win), image.Rect(0, 0, 200, 120))
	if directErr != nil {
		t.Fatalf("direct MIT-SHM capture failed: %v", directErr)
	}
	if len(direct.data) == 0 {
		t.Fatal("direct MIT-SHM capture returned no bytes")
	}
	raw, backend, err := x.x11Image(ctx, xproto.Drawable(win), image.Rect(0, 0, 200, 120))
	if err != nil {
		t.Fatal(err)
	}
	if backend != "xshm" || len(raw.data) == 0 {
		t.Fatalf("capture backend=%q bytes=%d", backend, len(raw.data))
	}

	expected, err := x.describeWindow(win)
	if err != nil || expected.PID != os.Getpid() || expected.ScopeID == "" {
		t.Fatalf("fixture identity=%+v err=%v", expected, err)
	}
	result := make(chan struct {
		changed bool
		err     error
	}, 1)
	go func() {
		changed, err := (x11{}).WaitForDamage(ctx, expected, 900*time.Millisecond)
		result <- struct {
			changed bool
			err     error
		}{changed, err}
	}()

	// Give the independent watcher enough time to create its Damage object,
	// then repaint repeatedly; this is an isolated Xvfb fixture.
	for i := 0; i < 5; i++ {
		time.Sleep(60 * time.Millisecond)
		pixel := uint32(0x22aa44 + i)
		if err := xproto.ChangeWindowAttributesChecked(x.conn, win, xproto.CwBackPixel, []uint32{pixel}).Check(); err != nil {
			t.Fatal(err)
		}
		if err := xproto.ClearAreaChecked(x.conn, false, win, 0, 0, 0, 0).Check(); err != nil {
			t.Fatal(err)
		}
	}
	got := <-result
	if got.err != nil || !got.changed {
		t.Fatalf("XDamage did not observe fixture repaint: changed=%v err=%v", got.changed, got.err)
	}
}
