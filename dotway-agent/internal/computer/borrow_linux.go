//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"time"

	"github.com/jezek/xgb/xproto"
)

// On X11 the pointer is shared and stays where the step left it, as in
// OpenSky. A pointer that moves away meanwhile is the person's.

const x11Buttons = xproto.KeyButMaskButton1 | xproto.KeyButMaskButton2 | xproto.KeyButMaskButton3

func (x *xClient) hand() (HandState, error) {
	state, err := xproto.QueryPointer(x.conn, x.root).Reply()
	if err != nil {
		return HandState{}, err
	}
	return HandState{Pointer: image.Pt(int(state.RootX), int(state.RootY)),
		Pressing: state.Mask&x11Buttons != 0, Shared: true}, nil
}

func (x11) Hand(ctx context.Context) (HandState, error) {
	x, err := openX(ctx)
	if err != nil {
		return HandState{}, err
	}
	defer x.close()
	return x.hand()
}

func (x *xClient) borrowPointer(ctx context.Context, p image.Point) error {
	notSent := func(err error) error {
		if errors.Is(err, ErrInputNotSent) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrInputNotSent, err)
	}
	for i := 0; ; i++ {
		hand, err := x.hand()
		if err != nil {
			return notSent(err)
		}
		if !hand.Pressing {
			break
		}
		if i == 100 {
			return notSent(ErrUserTookControl)
		}
		if err := wait(ctx, 50*time.Millisecond); err != nil {
			return notSent(err)
		}
	}
	if err := x.movePointer(ctx, p); err != nil {
		return notSent(err)
	}
	if err := wait(ctx, BorrowRest); err != nil {
		return notSent(err)
	}
	hand, err := x.hand()
	switch {
	case err != nil:
		return notSent(err)
	case hand.Pressing || hand.Pointer != p:
		return notSent(ErrUserTookControl)
	}
	if err := checkInput(ctx, &p); err != nil {
		return notSent(err)
	}
	return nil
}

func (x11) BorrowClick(ctx context.Context, p image.Point, button string, count int) error {
	detail, ok := map[string]byte{"left": 1, "right": 3}[button]
	if !ok || count < 1 || count > 2 {
		return fmt.Errorf("%w: unsupported mouse button or click count", ErrInputNotSent)
	}
	x, err := openInput(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInputNotSent, err)
	}
	defer x.close()
	if err := x.borrowPointer(ctx, p); err != nil {
		return err
	}
	for i := range count {
		if i > 0 {
			if err := wait(ctx, x.clickInterval()); err != nil {
				return err
			}
			if err := checkInput(ctx, &p); err != nil {
				return err
			}
		}
		if err := x.tap(xproto.ButtonPress, xproto.ButtonRelease, detail); err != nil {
			return err
		}
	}
	time.Sleep(BorrowHold)
	return nil
}

// x11WheelSteps turns a distance into wheel buttons, 100 for each.
func x11WheelSteps(dy int) (steps int, button byte) {
	button = 5
	if dy < 0 {
		button, dy = 4, -dy
	}
	return max(1, int(math.Round(float64(dy)/100))), button
}

func (x11) BorrowScroll(ctx context.Context, p image.Point, dy int) error {
	x, err := openInput(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInputNotSent, err)
	}
	defer x.close()
	if err := x.borrowPointer(ctx, p); err != nil {
		return err
	}
	steps, button := x11WheelSteps(dy)
	for i := range steps {
		if i > 0 {
			if err := wait(ctx, 12*time.Millisecond); err != nil {
				return err
			}
			if err := checkInput(ctx, &p); err != nil {
				return err
			}
		}
		if err := x.tap(xproto.ButtonPress, xproto.ButtonRelease, button); err != nil {
			return err
		}
	}
	time.Sleep(BorrowHold)
	return nil
}
