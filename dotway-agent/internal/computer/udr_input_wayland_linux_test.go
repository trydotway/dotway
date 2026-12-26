//go:build linux && !android

package computer

import (
	"testing"

	"dotway.dev/agent/internal/desktopruntime"
)

func TestWaylandUDRTargetMappingIsBoundToAuthorizedStream(t *testing.T) {
	b := &waylandUDRInputBackend{grant: &waylandRemoteDesktopGrant{
		target: PortalCaptureTarget{
			ID: "pw:9", Kind: "display",
			Bounds: Bounds{X: -100, Y: 20, Width: 800, Height: 600},
		},
		stream: 9,
	}}
	target := desktopruntime.Target{Bounds: desktopruntime.Rect{X: -100, Y: 20, Width: 800, Height: 600}}
	x, y, ok := b.targetPoint(target, desktopruntime.InputPoint{X: 100, Y: 120})
	if !ok || x != 200 || y != 100 {
		t.Fatalf("mapping=(%v,%v,%v), want=(200,100,true)", x, y, ok)
	}
	foreign := target
	foreign.Bounds.Width++
	if _, _, ok := b.targetPoint(foreign, desktopruntime.InputPoint{X: 100, Y: 120}); ok {
		t.Fatal("mismatched target geometry was accepted")
	}
	if _, _, ok := b.targetPoint(target, desktopruntime.InputPoint{X: -101, Y: 120}); ok {
		t.Fatal("out-of-stream point was accepted")
	}
}

func TestWaylandUDRPortalMappings(t *testing.T) {
	for name, want := range map[string]int32{"left": 0x110, "right": 0x111, "middle": 0x112} {
		got, ok := waylandPortalButton(name)
		if !ok || got != want {
			t.Fatalf("button %s=(%d,%v), want=(%d,true)", name, got, ok, want)
		}
	}
	if _, ok := waylandPortalButton("x1"); ok {
		t.Fatal("unsupported pointer button was accepted")
	}
	if sym, ok := x11LogicalKeysym("ctrl"); !ok || sym != 0xffe3 {
		t.Fatalf("ctrl keysym=(%x,%v)", sym, ok)
	}
}

func TestWaylandUDRWheelMatchesPortableDirection(t *testing.T) {
	got := waylandWheelSteps(2, 3)
	if len(got) != 2 || got[0] != (waylandWheel{axis: 0, steps: -3}) || got[1] != (waylandWheel{axis: 1, steps: 2}) {
		t.Fatalf("wheel=%+v", got)
	}
	if got := waylandWheelSteps(0, -1); len(got) != 1 || got[0].steps != 1 {
		t.Fatalf("scroll down=%+v", got)
	}
}
