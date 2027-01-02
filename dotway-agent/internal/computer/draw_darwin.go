//go:build darwin

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"time"
)

func (quartzDesktop) Draw(ctx context.Context, points []image.Point) (result error) {
	if len(points) < 2 || len(points) > 64 {
		return errors.New("draw requires 2-64 points")
	}
	q, err := beginQuartz(ctx)
	if err != nil {
		return err
	}
	route, err := q.route()
	if err != nil {
		return err
	}
	displays, _, err := q.displays()
	if err != nil {
		return err
	}
	for _, point := range points {
		onDisplay := false
		for _, display := range displays {
			b := display.Bounds
			if point.In(image.Rect(b.X, b.Y, b.X+b.Width, b.Y+b.Height)) {
				onDisplay = true
			}
		}
		if !onDisplay {
			return errors.New("draw point is outside desktop bounds")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The window that takes the press keeps the whole stroke.
	if err := route.checkInitial(ctx, &points[0]); err != nil {
		return err
	}
	window, err := route.windowAt(ctx, points[0])
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInputNotSent, err)
	}
	post := func(kind uint32, p image.Point) error {
		event := q.makeMouseEvent(0, kind, cgPoint{float64(p.X), float64(p.Y)}, 0)
		if event == 0 {
			return errors.New("could not create macOS mouse event")
		}
		defer q.release(event)
		q.setFlags(event, 0)
		route.mouse(event, window)
		return nil
	}
	if err := post(1, points[0]); err != nil {
		return err
	}
	last := points[0]
	hold := requestedDragHold(ctx, 0)
	defer func() {
		_ = wait(ctx, hold)
		if err := post(2, last); result == nil {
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
		if err := route.check(ctx, &point); err != nil {
			return err
		}
		if err := post(6, point); err != nil {
			return err
		}
		last = point
		if err := wait(ctx, 8*time.Millisecond); err != nil {
			return err
		}
	}
	return nil
}
