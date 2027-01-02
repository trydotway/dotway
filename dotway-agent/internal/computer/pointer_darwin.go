package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
)

func (quartzDesktop) Move(ctx context.Context, p image.Point) error {
	q, err := beginQuartz(ctx)
	if err != nil {
		return err
	}
	route, err := q.route()
	if err != nil {
		return err
	}
	return q.movePointer(ctx, p, route)
}

func (q *quartzAPI) movePointer(ctx context.Context, p image.Point, route inputRoute) error {
	displays, _, err := q.displays()
	if err != nil {
		return err
	}
	for _, display := range displays {
		b := display.Bounds
		if p.In(image.Rect(b.X, b.Y, b.X+b.Width, b.Y+b.Height)) {
			if err := route.checkInitial(ctx, &p); err != nil {
				return err
			}
			window, err := route.windowAt(ctx, p)
			if err != nil {
				return fmt.Errorf("%w: %w", ErrInputNotSent, err)
			}
			event := q.makeMouseEvent(0, 5, cgPoint{float64(p.X), float64(p.Y)}, 0)
			if event == 0 {
				return errors.New("could not create macOS move event")
			}
			defer q.release(event)
			q.setFlags(event, 0)
			route.mouse(event, window)
			return nil
		}
	}
	return errors.New("mouse coordinates are outside desktop bounds")
}

func (quartzDesktop) Scroll(ctx context.Context, p image.Point, dx, dy int) error {
	q, err := beginQuartz(ctx)
	if err != nil {
		return err
	}
	route, err := q.route()
	if err != nil {
		return err
	}
	if q.makeScrollEvent == nil || q.setEventLocation == nil {
		return ErrUnavailable
	}
	if err := q.movePointer(ctx, p, route); err != nil {
		return err
	}
	if err := route.check(ctx, &p); err != nil {
		return err
	}
	window, err := route.windowAt(ctx, p)
	if err != nil {
		return err
	}
	event := q.makeScrollEvent(0, 1, 2, int32(dy), int32(-dx), 0) // line units, vertical and horizontal
	if event == 0 {
		return errors.New("could not create macOS scroll event")
	}
	defer q.release(event)
	q.setEventLocation(event, cgPoint{float64(p.X), float64(p.Y)})
	q.setFlags(event, 0)
	route.mouse(event, window)
	return nil
}
