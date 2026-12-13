//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"image"
	"time"

	"github.com/jezek/xgb/xproto"
)

func (x11) Draw(ctx context.Context, points []image.Point) (result error) {
	if len(points) < 2 || len(points) > 64 {
		return errors.New("draw requires 2-64 points")
	}
	x, err := openInput(ctx)
	if err != nil {
		return err
	}
	defer x.close()
	bounds, err := x.geometry(xproto.Drawable(x.root))
	if err != nil {
		return err
	}
	for _, p := range points {
		if !p.In(bounds) || p.X > 32767 || p.Y > 32767 {
			return errors.New("draw point is outside desktop bounds")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := x.input(xproto.MotionNotify, 0, points[0]); err != nil {
		return err
	}
	if err := x.input(xproto.ButtonPress, 1, points[0]); err != nil {
		return err
	}
	hold := requestedDragHold(ctx, 0)
	defer func() {
		_ = wait(context.WithoutCancel(ctx), hold)
		if err := x.input(xproto.ButtonRelease, 1, image.Point{}); result == nil {
			result = err
		}
	}()
	if err := wait(ctx, hold); err != nil {
		return err
	}
	for _, point := range points[1:] {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := x.input(xproto.MotionNotify, 0, point); err != nil {
			return err
		}
		if err := wait(ctx, 8*time.Millisecond); err != nil {
			return err
		}
	}
	return nil
}
