//go:build windows

package computer

import (
	"context"
	"errors"
	"image"
	"time"
)

const dragHold = 50 * time.Millisecond

func (winDesktop) Draw(ctx context.Context, points []image.Point) (result error) {
	if len(points) < 2 || len(points) > 64 {
		return errors.New("draw requires 2-64 points")
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return err
	}
	defer end()
	if WorkWindow(ctx) != "" {
		return strokeWork(ctx, points)
	}
	hold := requestedDragHold(ctx, dragHold)
	bounds := virtualWindowsBounds()
	for _, p := range points {
		if !p.In(bounds) {
			return errors.New("draw point is outside desktop bounds")
		}
	}
	if err := checkInitialInput(ctx, &points[0]); err != nil {
		return err
	}
	if ok, _, err := setCursor.Call(uintptr(points[0].X), uintptr(points[0].Y)); ok == 0 {
		return winError("SetCursorPos", err)
	}
	if err := checkWindowsClick(ctx, points[0]); err != nil {
		return err
	}
	showPointer(ctx, 0, points[0], pointerPresses)
	last := points[0]
	defer func() { showPointer(ctx, 0, last, pointerLifts) }()
	if err := submitWindows([]winInput{{union: mouseInput{flags: 2}}}); err != nil {
		return err
	}
	defer func() {
		// Hold before release so drag targets register the final position.
		_ = wait(ctx, hold)
		if err := submitWindows([]winInput{{union: mouseInput{flags: 4}}}); result == nil {
			result = err
		}
	}()
	if err := wait(ctx, hold); err != nil {
		return err
	}
	for _, point := range points[1:] {
		if err := checkInput(ctx, &point); err != nil {
			return err
		}
		if ok, _, err := setCursor.Call(uintptr(point.X), uintptr(point.Y)); ok == 0 {
			return winError("SetCursorPos", err)
		}
		showPointer(ctx, 0, point, pointerMoves)
		last = point
		if err := wait(ctx, 8*time.Millisecond); err != nil {
			return err
		}
	}
	return nil
}
