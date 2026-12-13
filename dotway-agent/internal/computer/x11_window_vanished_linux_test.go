package computer

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jezek/xgb/xproto"
)

func TestX11WindowVanishedClassifiesDestroyedWindows(t *testing.T) {
	drawable := xproto.DrawableError{NiceName: "Drawable", BadValue: 44041683}
	window := xproto.WindowError{NiceName: "Window", BadValue: 7}
	for _, err := range []error{drawable, window, fmt.Errorf("geometry: %w", drawable)} {
		if !x11WindowVanished(err) {
			t.Fatalf("%v should count as a vanished window", err)
		}
	}
	for _, err := range []error{xproto.AccessError{NiceName: "Access"}, errors.New("BadDrawable as text")} {
		if x11WindowVanished(err) {
			t.Fatalf("%v is not a vanished window", err)
		}
	}
}
