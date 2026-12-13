//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"image"
	"slices"
	"testing"

	"github.com/jezek/xgb/xproto"
)

func TestX11CancelledChordReleasesModifier(t *testing.T) {
	xvfbFixture(t)
	x, err := openX(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	fixtureWindow(t, x)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checks := 0
	ctx = WithInputCheck(ctx, func(ctx context.Context, _ *image.Point) error {
		checks++
		if checks == 3 {
			cancel()
		}
		return ctx.Err()
	})
	err = New().(Keyer).Key(ctx, KeyChord{Key: "t", Mods: ModCtrl})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrInputNotSent) {
		t.Fatalf("modifier cancellation receipt: %v", err)
	}
	codes, err := x.keycodes(0xffe3)
	if err != nil {
		t.Fatal(err)
	}
	ctrl := codes[0xffe3]
	want := []fixtureKeyEvent{{ctrl, true}, {ctrl, false}}
	if got := fixtureKeyEvents(t, x); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want only Ctrl down/up: %v", got, want)
	}
	state, err := xproto.QueryPointer(x.conn, x.root).Reply()
	if err != nil || state.Mask&xproto.KeyButMaskControl != 0 {
		t.Fatalf("Ctrl remained held after cancellation: %+v / %v", state, err)
	}
}

func TestX11NamedKeysAndTextControls(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	fixtureWindow(t, x)
	backend := New()
	const tab, enter, escape xproto.Keysym = 0xff09, 0xff0d, 0xff1b
	codes, err := x.keycodes('1', tab, '2', enter, escape)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.Type(ctx, "1\t2\n", 0); err != nil {
		t.Fatal(err)
	}
	if err := backend.(Keyer).Key(ctx, KeyChord{Key: "escape"}); err != nil {
		t.Fatal(err)
	}
	var want []fixtureKeyEvent
	for _, symbol := range []xproto.Keysym{'1', tab, '2', enter, escape} {
		code := codes[symbol]
		want = append(want, fixtureKeyEvent{code, true}, fixtureKeyEvent{code, false})
	}
	if got := fixtureKeyEvents(t, x); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want matching down/up events for digits, Tab, Return and Escape: %v", got, want)
	}
}

type fixtureKeyEvent struct {
	code byte
	down bool
}

func fixtureKeyEvents(t *testing.T, x *xClient) []fixtureKeyEvent {
	t.Helper()
	if _, err := xproto.QueryPointer(x.conn, x.root).Reply(); err != nil {
		t.Fatal(err)
	}
	var keys []fixtureKeyEvent
	for {
		event, err := x.conn.PollForEvent()
		if err != nil {
			t.Fatal(err)
		}
		switch event := event.(type) {
		case nil:
			return keys
		case xproto.KeyPressEvent:
			keys = append(keys, fixtureKeyEvent{byte(event.Detail), true})
		case xproto.KeyReleaseEvent:
			keys = append(keys, fixtureKeyEvent{byte(event.Detail), false})
		}
	}
}
