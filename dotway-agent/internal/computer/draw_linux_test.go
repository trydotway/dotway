//go:build linux && !android

package computer

import (
	"context"
	"image"
	"testing"

	"github.com/jezek/xgb/xproto"
)

func TestX11DrawInIsolatedDesktop(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	backend := x11{}
	points := []image.Point{image.Pt(120, 130), image.Pt(140, 150), image.Pt(170, 180)}
	if err := backend.Draw(ctx, points); err != nil {
		t.Fatal(err)
	}
	client, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()
	pointer, err := xproto.QueryPointer(client.conn, client.root).Reply()
	if err != nil {
		t.Fatal(err)
	}
	if pointer.RootX != int16(points[2].X) || pointer.RootY != int16(points[2].Y) {
		t.Fatalf("pointer ended at (%d,%d)", pointer.RootX, pointer.RootY)
	}
	if pointer.Mask&xproto.KeyButMaskButton1 != 0 {
		t.Fatal("draw left the mouse button pressed")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := backend.Draw(canceled, points); err == nil {
		t.Fatal("canceled draw was accepted")
	}
}
