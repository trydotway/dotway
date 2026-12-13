//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"image"

	"github.com/jezek/xgb/xproto"
)

func (x11) Move(ctx context.Context, p image.Point) error {
	x, err := openInput(ctx)
	if err != nil {
		return err
	}
	defer x.close()
	return x.movePointer(ctx, p)
}

func (x *xClient) movePointer(ctx context.Context, p image.Point) error {
	bounds, err := x.geometry(xproto.Drawable(x.root))
	if err != nil {
		return err
	}
	if !p.In(bounds) || p.X > 32767 || p.Y > 32767 {
		return errors.New("mouse coordinates are outside desktop bounds")
	}
	if err := checkInitialInput(ctx, &p); err != nil {
		return err
	}
	return x.input(xproto.MotionNotify, 0, p)
}

func (x11) Scroll(ctx context.Context, p image.Point, dx, dy int) error {
	x, err := openInput(ctx)
	if err != nil {
		return err
	}
	defer x.close()
	if err := x.movePointer(ctx, p); err != nil {
		return err
	}
	for _, axis := range []struct {
		ticks              int
		positive, negative byte
	}{{dy, 4, 5}, {dx, 7, 6}} {
		button := axis.positive
		if axis.ticks < 0 {
			button = axis.negative
			axis.ticks = -axis.ticks
		}
		for range axis.ticks {
			if err := checkInput(ctx, &p); err != nil {
				return err
			}
			if err := x.tap(xproto.ButtonPress, xproto.ButtonRelease, button); err != nil {
				return err
			}
		}
	}
	return nil
}
