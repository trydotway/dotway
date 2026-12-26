package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"time"
	"unsafe"
)

var clipCursor = user32.NewProc("ClipCursor")

const (
	mouseMoveExact = 0xC001 // MOVE, ABSOLUTE, VIRTUALDESK
	mouseWheel     = 0x0800
)

func windowsPointer() (image.Point, error) {
	var p struct{ X, Y int32 }
	if ok, _, err := getCursorPosition.Call(uintptr(unsafe.Pointer(&p))); ok == 0 {
		return image.Point{}, winError("GetCursorPos", err)
	}
	return image.Pt(int(p.X), int(p.Y)), nil
}

func windowsKeyDown(vk int) bool {
	state, _, _ := getAsyncKeyState.Call(uintptr(vk))
	return state&0x8000 != 0
}

func windowsPressing() bool { return windowsKeyDown(1) || windowsKeyDown(2) || windowsKeyDown(4) }

func (winDesktop) Hand(ctx context.Context) (HandState, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return HandState{}, err
	}
	defer end()
	p, err := windowsPointer()
	if err != nil {
		return HandState{}, err
	}
	state := HandState{Pointer: p, Pressing: windowsPressing()}
	for vk := 8; vk < 223; vk++ {
		if vk >= 0xC3 && vk <= 0xDA { // game controller states
			continue
		}
		if windowsKeyDown(vk) {
			state.Keys = append(state.Keys, vk)
		}
	}
	return state, nil
}

// windowsAbsolute encodes a pixel for an absolute mouse event. Windows counts
// positions over all displays in 65,536 steps; rounding up lands on the same
// pixel when Windows rounds down.
func windowsAbsolute(value, size int) (int32, bool) {
	if value < 0 || value >= size {
		return 0, false
	}
	encoded := int(math.Ceil(float64(value) * 65536 / float64(size)))
	return int32(encoded), encoded < 65536 && encoded*size/65536 == value
}

// windowsClickEvents places the pointer and presses the button in one list, so
// nothing can come between the position and the click.
func windowsClickEvents(p image.Point, desktop image.Rectangle, button string, count int) ([]winInput, error) {
	down := uint32(2)
	switch button {
	case "left":
	case "right":
		down = 8
	default:
		return nil, errors.New("unsupported mouse button")
	}
	if count < 1 || count > 2 {
		return nil, errors.New("click count must be 1 or 2")
	}
	x, okX := windowsAbsolute(p.X-desktop.Min.X, desktop.Dx())
	y, okY := windowsAbsolute(p.Y-desktop.Min.Y, desktop.Dy())
	if !okX || !okY {
		return nil, errors.New("the display changed: the point has no exact pixel")
	}
	events := []winInput{{union: mouseInput{x: x, y: y, flags: mouseMoveExact}}}
	for range count {
		events = append(events, winInput{union: mouseInput{flags: down}}, winInput{union: mouseInput{flags: down << 1}})
	}
	return events, nil
}

func submitBorrowed(events []winInput) error {
	size := unsafe.Sizeof(events[0])
	sent, _, err := sendInput.Call(uintptr(len(events)), uintptr(unsafe.Pointer(&events[0])), size)
	if int(sent) == len(events) {
		return nil
	}
	if sent == 0 {
		return fmt.Errorf("%w: %w", ErrInputNotSent, winError("SendInput", err))
	}
	// Never leave a button down.
	if last := events[sent-1].union.flags; last == 2 || last == 8 {
		release := winInput{union: mouseInput{flags: last << 1}}
		sendInput.Call(1, uintptr(unsafe.Pointer(&release)), size)
	}
	return winError("SendInput", err)
}

// borrowWindows sends act at most once, right after the last check.
func borrowWindows(ctx context.Context, p image.Point, rest time.Duration, shows pointerAct, act func() error) error {
	notSent := func(err error) error {
		if errors.Is(err, ErrInputNotSent) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrInputNotSent, err)
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return notSent(err)
	}
	defer end()
	if !p.In(virtualWindowsBounds()) {
		return notSent(errors.New("mouse coordinates are outside desktop bounds"))
	}
	// Never click in the middle of somebody's drag.
	for i := 0; windowsPressing(); i++ {
		if i == 100 {
			return notSent(ErrUserTookControl)
		}
		if err := wait(ctx, 50*time.Millisecond); err != nil {
			return notSent(err)
		}
	}
	if err := checkInput(ctx, &p); err != nil {
		return notSent(err)
	}
	home, err := windowsPointer()
	if err != nil {
		return notSent(err)
	}
	if home == p {
		// The pointer is there already, so nothing has to notice it first.
		rest = 0
	}
	if ok, _, err := setCursor.Call(uintptr(p.X), uintptr(p.Y)); ok == 0 {
		return notSent(winError("SetCursorPos", err))
	}
	area := winRect{int32(p.X), int32(p.Y), int32(p.X + 1), int32(p.Y + 1)}
	pinned, _, _ := clipCursor.Call(uintptr(unsafe.Pointer(&area)))
	defer func() {
		if pinned != 0 {
			clipCursor.Call(0)
		}
		back := home
		if now, err := windowsPointer(); err == nil && now != home {
			// No hand gets farther than this in the time of a loan.
			if hand := now.Sub(p); math.Hypot(float64(hand.X), float64(hand.Y)) <= 200 {
				back = home.Add(hand)
			}
		}
		setCursor.Call(uintptr(back.X), uintptr(back.Y))
	}()
	if pinned == 0 {
		return notSent(errors.New("Windows could not keep the pointer on the target"))
	}
	if err := wait(ctx, rest); err != nil {
		return notSent(err)
	}
	if windowsPressing() {
		return notSent(ErrUserTookControl)
	}
	if now, err := windowsPointer(); err != nil || now != p {
		setCursor.Call(uintptr(p.X), uintptr(p.Y))
		if now, err = windowsPointer(); err != nil || now != p {
			return notSent(errors.New("the pointer moved off the target"))
		}
	}
	if err := checkInput(ctx, &p); err != nil {
		return notSent(err)
	}
	showPointer(ctx, 0, p, shows)
	if err := act(); err != nil {
		return err
	}
	time.Sleep(BorrowHold) // the input is out; a cancel must not cut the loan short
	return nil
}

func (winDesktop) BorrowClick(ctx context.Context, p image.Point, button string, count int) error {
	return borrowWindows(ctx, p, BorrowRest, pointerClicks, func() error {
		events, err := windowsClickEvents(p, virtualWindowsBounds(), button, count)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInputNotSent, err)
		}
		return submitBorrowed(events)
	})
}

func (winDesktop) BorrowScroll(ctx context.Context, p image.Point, dy int) error {
	return borrowWindows(ctx, p, BorrowWheelRest, pointerMoves, func() error {
		return submitBorrowed([]winInput{{union: mouseInput{data: uint32(int32(-dy)), flags: mouseWheel}}})
	})
}
