//go:build linux && !android

package computer

import (
	"encoding/binary"
	"image"
	"testing"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func TestXSettingsDoubleClick(t *testing.T) {
	name := "Net/DoubleClickTime"
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		padded := (len(name) + 3) &^ 3
		property := make([]byte, 12+8+padded+4)
		if order == binary.BigEndian {
			property[0] = 1
		}
		order.PutUint32(property[8:], 1)
		order.PutUint16(property[14:], uint16(len(name)))
		copy(property[16:], name)
		order.PutUint32(property[len(property)-4:], 450)
		if got := xSettingsDoubleClick(property); got != 450 {
			t.Fatalf("%v setting = %d", order, got)
		}
		for length := range len(property) {
			if got := xSettingsDoubleClick(property[:length]); got != 0 {
				t.Fatalf("truncated property length %d = %d", length, got)
			}
		}
	}
}

func TestX11ClickCountAndModifierRelease(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	fixtureWindow(t, x)
	if err := New().(ClickController).ClickWithOptions(ctx, image.Pt(40, 50), "left", 3, ModCtrl); err != nil {
		t.Fatal(err)
	}
	next := func() xgb.Event {
		t.Helper()
		for {
			event, err := x.conn.WaitForEvent()
			if err != nil || event == nil {
				t.Fatalf("X11 event: %v", err)
			}
			if _, mapping := event.(xproto.MappingNotifyEvent); !mapping {
				return event
			}
		}
	}
	if event := next(); event.Bytes()[0] != xproto.KeyPress {
		t.Fatalf("modifier press = %T", event)
	}
	for range 3 {
		press, ok := next().(xproto.ButtonPressEvent)
		if !ok || press.Detail != 1 || press.State&xproto.KeyButMaskControl == 0 {
			t.Fatalf("left click without Ctrl: %+v", press)
		}
		release, ok := next().(xproto.ButtonReleaseEvent)
		if !ok || release.Detail != 1 {
			t.Fatalf("left button release = %+v", release)
		}
	}
	if event := next(); event.Bytes()[0] != xproto.KeyRelease {
		t.Fatalf("modifier release = %T", event)
	}
	state, err := xproto.QueryPointer(x.conn, x.root).Reply()
	if err != nil || state.Mask&xproto.KeyButMaskControl != 0 {
		t.Fatalf("Ctrl stayed down: %+v / %v", state, err)
	}
}
