//go:build linux && !android && cgo && pipewire

package computer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"testing"

	"github.com/jezek/xgb/xproto"
)

// Every X11 program can click on the sign, so it must never show something that
// waits for an answer.
func TestSignTakesNoQuestion(t *testing.T) {
	o := &badgeOverlay{}
	for name, u := range map[string]waylandBadgeUpdate{
		"card": {card: &PromptDecision{}}, "aside": {card: &PromptDecision{}, aside: true}, "collapse": {collapse: true},
	} {
		if err := o.update(u); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if o.dirty {
		t.Error("something was drawn")
	}
}

func TestQuestionWindowIsNotUsedForACall(t *testing.T) {
	onGNOME(t, true)
	possible := overlayPossible
	t.Cleanup(func() { overlayPossible = possible })
	overlayPossible = func() bool { return true }
	l := &waylandBadge{asks: true}
	for _, mode := range []ControlMode{ControlObserving, ControlControlling} {
		if err := l.Present(WithPortalInput(t.Context()), mode); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", mode, err)
		}
	}
	if l.TookFocus() {
		t.Error("a lease without a window took the keyboard")
	}
}

func TestSignNeedsXwayland(t *testing.T) {
	l := &waylandBadge{}
	t.Setenv("XAUTHORITY", t.TempDir()+"/none")
	for _, display := range []string{"", ":0", "elsewhere:0", "/tmp/x"} {
		t.Setenv("DISPLAY", display)
		if o, err := openBadgeOverlay(l); o != nil || !errors.Is(err, ErrUnavailable) {
			t.Errorf("%q: %v %v", display, o, err)
		}
	}
}

func TestSyncRequestEncoding(t *testing.T) {
	o := &badgeOverlay{sync: 134}
	want := binary.NativeEndian.AppendUint16([]byte{134, 3}, 4)
	for _, w := range []uint32{0x600001, 0, 6} {
		want = binary.NativeEndian.AppendUint32(want, w)
	}
	if got := o.syncRequest(3, 0x600001, 0, 6); !bytes.Equal(got, want) {
		t.Fatalf("%x, want %x", got, want)
	}
}

// The sign reacts to its own windows and to the left button only.
func TestSignPointerRules(t *testing.T) {
	b, err := newBadge(96)
	if err != nil {
		t.Fatal(err)
	}
	g, ok := goldenLayoutFor(image.Rect(0, 32, 1280, 720), 96)
	if !ok {
		t.Fatal("no layout")
	}
	s := &overlaySign{id: 7, g: g, brush: b, at: g.chip.Min}
	stop := g.stop.Min.Add(g.stop.Size().Div(2))
	l := &waylandBadge{stop: make(chan struct{})}
	o := &badgeOverlay{l: l, signs: []*overlaySign{s}, stopState: stopPressed}
	press := func(id xproto.Window, button byte, p image.Point) {
		o.handle(xproto.ButtonPressEvent{Event: id, Detail: xproto.Button(button), EventX: int16(p.X), EventY: int16(p.Y)})
	}
	press(8, 1, stop)
	press(7, 3, stop)
	press(7, 1, image.Pt(2, 2))
	if signalledStop(l.stop) || s.drag {
		t.Fatal("a press beside the sign counted")
	}
	press(7, 1, g.stop.Min.Sub(image.Pt(60, -10)))
	if !s.drag || signalledStop(l.stop) {
		t.Fatal("the sign cannot be moved")
	}
	o.handle(xproto.ButtonReleaseEvent{Event: 7})
	press(7, 1, stop)
	if s.drag || !signalledStop(l.stop) {
		t.Fatal("Stop does not work")
	}
	o.handle(xproto.DestroyNotifyEvent{Window: 8})
	if o.gone != nil {
		t.Fatal("another window ended the sign")
	}
	o.handle(xproto.DestroyNotifyEvent{Window: 7})
	if !errors.Is(o.gone, ErrUnavailable) {
		t.Fatal(o.gone)
	}
}
