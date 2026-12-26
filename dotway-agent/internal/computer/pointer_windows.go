package computer

import (
	"context"
	"errors"
	"image"
)

func (winDesktop) Move(ctx context.Context, p image.Point) error {
	end, err := beginWindows(ctx)
	if err != nil {
		return err
	}
	defer end()
	if WorkWindow(ctx) != "" {
		target, end, err := beginWork(ctx, p)
		if err != nil {
			return err
		}
		defer end()
		showPointer(ctx, target.root, p, pointerMoves)
		return target.pointer(wmMouseMove, 0, p)
	}
	return moveWindows(ctx, p)
}

func moveWindows(ctx context.Context, p image.Point) error {
	if !p.In(virtualWindowsBounds()) {
		return errors.New("mouse coordinates are outside desktop bounds")
	}
	if err := checkInitialInput(ctx, &p); err != nil {
		return err
	}
	ok, _, err := setCursor.Call(uintptr(p.X), uintptr(p.Y))
	if ok == 0 {
		return winError("SetCursorPos", err)
	}
	showPointer(ctx, 0, p, pointerMoves)
	return nil
}

func (winDesktop) Scroll(ctx context.Context, p image.Point, dx, dy int) error {
	end, err := beginWindows(ctx)
	if err != nil {
		return err
	}
	defer end()
	if WorkWindow(ctx) != "" {
		return scrollWork(ctx, p, dx, dy)
	}
	if err := moveWindows(ctx, p); err != nil {
		return err
	}
	if err := checkWindowsClick(ctx, p); err != nil {
		return err
	}
	var events []winInput
	if dx != 0 {
		events = append(events, winInput{union: mouseInput{data: uint32(int32(dx * 120)), flags: 0x1000}}) // HWHEEL
	}
	if dy != 0 {
		events = append(events, winInput{union: mouseInput{data: uint32(int32(dy * 120)), flags: 0x0800}}) // WHEEL
	}
	return submitWindows(events)
}
