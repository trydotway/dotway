package computer

import (
	"context"
	"time"
	"unicode/utf16"

	"dotway.dev/agent/internal/desktopruntime"
)

type darwinUDRInputBackend struct{ state quartzInputState }

func NewDarwinUDRInputBackend() desktopruntime.InputBackend { return &darwinUDRInputBackend{} }

func NewNativeUDRInputBackend(context.Context) (desktopruntime.InputBackend, error) {
	return NewDarwinUDRInputBackend(), nil
}
func (*darwinUDRInputBackend) ID() string { return "macos_quartz_cgevent" }

func (*darwinUDRInputBackend) Capabilities() desktopruntime.InputBackendCapabilities {
	return desktopruntime.InputBackendCapabilities{
		Move: true, Click: true, Scroll: true, Drag: true,
		KeyChord: true, TypeText: true,
		PhysicalConflictDetection: false,
		AbsolutePointer:           true, ExactTargetFence: true,
		UnicodeText: true, IME: false, MaxTextBytes: 64 << 10,
	}
}

func darwinUDRBlocked(message string, cause error) error {
	return &desktopruntime.Error{Category: "INPUT_BLOCKED_BEFORE_SEND", Message: message, Cause: cause}
}

func darwinTargetContains(target desktopruntime.Target, p desktopruntime.InputPoint) bool {
	return target.Bounds.Width > 0 && target.Bounds.Height > 0 &&
		p.X >= target.Bounds.X && p.X < target.Bounds.X+target.Bounds.Width &&
		p.Y >= target.Bounds.Y && p.Y < target.Bounds.Y+target.Bounds.Height
}

func (*darwinUDRInputBackend) PhysicalState(context.Context, desktopruntime.Target) (desktopruntime.PhysicalInputState, error) {
	return desktopruntime.PhysicalInputState{Supported: false}, nil
}

// This backend sends single halves of clicks and keys, which only the event
// stream of the whole system keeps together. With single apps chosen on macOS
// 27.3 it stays off, and the ordinary path sends the input.
func beginDarwinUDR(ctx context.Context) (*quartzAPI, error) {
	q, err := beginQuartz(ctx)
	if err != nil {
		return nil, darwinUDRBlocked("macOS console session is unavailable", err)
	}
	if (quartzDesktop{}).InputScope() != ControlAllApps {
		return nil, darwinUDRBlocked("macOS does not let Dotway Agent send input to the whole system", ErrConsentRequired)
	}
	return q, nil
}

func (b *darwinUDRInputBackend) Move(ctx context.Context, target desktopruntime.Target, p desktopruntime.InputPoint) (desktopruntime.InputEffectResult, error) {
	if !darwinTargetContains(target, p) {
		return desktopruntime.InputEffectResult{}, darwinUDRBlocked("pointer coordinate is outside the authorized macOS target", nil)
	}
	q, err := beginDarwinUDR(ctx)
	if err != nil {
		return desktopruntime.InputEffectResult{}, err
	}
	if err := checkInitialInput(ctx, nil); err != nil {
		return desktopruntime.InputEffectResult{}, darwinUDRBlocked("input fence rejected macOS pointer move", err)
	}
	point := imagePoint(p)
	if err := q.postUDRMouse(b.state.move(point)); err != nil {
		return desktopruntime.InputEffectResult{}, err
	}
	b.state.moved(point)
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}

func (q *quartzAPI) postUDRMouse(m quartzMouse) error {
	event := q.makeMouseEvent(0, m.kind, cgPoint{float64(m.at.X), float64(m.at.Y)}, m.button)
	if event == 0 {
		return darwinUDRBlocked("CGEventCreateMouseEvent failed", nil)
	}
	defer q.release(event)
	if m.clicks != 0 {
		q.setEventInt(event, 1, m.clicks) // kCGMouseEventClickState
	}
	q.postEvent(0, event)
	return nil
}

func (b *darwinUDRInputBackend) Button(ctx context.Context, target desktopruntime.Target, button string, down bool) (desktopruntime.InputEffectResult, error) {
	now := time.Now()
	event, ok := b.state.button(button, down, now)
	if !ok {
		return desktopruntime.InputEffectResult{}, darwinUDRBlocked("macOS mouse button is unsupported or has no pointer location", nil)
	}
	q, err := beginDarwinUDR(ctx)
	if err != nil {
		return desktopruntime.InputEffectResult{}, err
	}
	if err := checkInitialInput(ctx, nil); err != nil {
		return desktopruntime.InputEffectResult{}, darwinUDRBlocked("input fence rejected macOS mouse button", err)
	}
	if err := q.postUDRMouse(event); err != nil {
		return desktopruntime.InputEffectResult{}, err
	}
	if down {
		b.state.pressed(button, event, now)
	} else {
		b.state.released()
	}
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}

func (b *darwinUDRInputBackend) Scroll(ctx context.Context, target desktopruntime.Target, dx, dy int) (desktopruntime.InputEffectResult, error) {
	q, err := beginDarwinUDR(ctx)
	if err != nil {
		return desktopruntime.InputEffectResult{}, err
	}
	if q.makeScrollEvent == nil {
		return desktopruntime.InputEffectResult{}, darwinUDRBlocked("macOS scroll API is unavailable", nil)
	}
	if err := checkInitialInput(ctx, nil); err != nil {
		return desktopruntime.InputEffectResult{}, darwinUDRBlocked("input fence rejected macOS scroll", err)
	}
	event := q.makeScrollEvent(0, 1, 2, int32(dy), int32(-dx), 0)
	if event == 0 {
		return desktopruntime.InputEffectResult{}, darwinUDRBlocked("CGEventCreateScrollWheelEvent2 failed", nil)
	}
	defer q.release(event)
	if b.state.known && q.setEventLocation != nil {
		q.setEventLocation(event, cgPoint{float64(b.state.at.X), float64(b.state.at.Y)})
	}
	q.postEvent(0, event)
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}

func darwinUDRKeycode(key string) (uint16, bool) {
	if code, ok := darwinKeycodes[key]; ok {
		return code, true
	}
	switch key {
	case "shift":
		return 56, true
	case "ctrl":
		return 59, true
	case "alt":
		return 58, true
	case "meta":
		return 55, true
	default:
		return 0, false
	}
}

func (b *darwinUDRInputBackend) Key(ctx context.Context, target desktopruntime.Target, key string, down bool) (desktopruntime.InputEffectResult, error) {
	code, ok := darwinUDRKeycode(key)
	if !ok {
		return desktopruntime.InputEffectResult{}, darwinUDRBlocked("logical key is unavailable in the macOS adapter", nil)
	}
	q, err := beginDarwinUDR(ctx)
	if err != nil {
		return desktopruntime.InputEffectResult{}, err
	}
	if err := checkInitialInput(ctx, nil); err != nil {
		return desktopruntime.InputEffectResult{}, darwinUDRBlocked("input fence rejected macOS key event", err)
	}
	event := q.makeKeyEvent(0, code, down)
	if event == 0 {
		return desktopruntime.InputEffectResult{}, darwinUDRBlocked("CGEventCreateKeyboardEvent failed", nil)
	}
	defer q.release(event)
	if q.setFlags != nil {
		q.setFlags(event, darwinFlags(b.state.keyFlags(key, down)))
	}
	q.postEvent(0, event)
	b.state.keyed(key, down)
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}

func (*darwinUDRInputBackend) Text(ctx context.Context, target desktopruntime.Target, text string) (desktopruntime.InputEffectResult, error) {
	if text == "" {
		return desktopruntime.InputEffectResult{Completed: true}, nil
	}
	q, err := beginDarwinUDR(ctx)
	if err != nil {
		return desktopruntime.InputEffectResult{}, err
	}
	if err := checkInitialInput(ctx, nil); err != nil {
		return desktopruntime.InputEffectResult{}, darwinUDRBlocked("input fence rejected macOS text", err)
	}
	units := utf16.Encode([]rune(text))
	down, up := q.makeKeyEvent(0, 0, true), q.makeKeyEvent(0, 0, false)
	if down == 0 || up == 0 {
		if down != 0 {
			q.release(down)
		}
		if up != 0 {
			q.release(up)
		}
		return desktopruntime.InputEffectResult{}, darwinUDRBlocked("CGEventCreateKeyboardEvent failed", nil)
	}
	defer q.release(down)
	defer q.release(up)
	q.setUnicode(down, uintptr(len(units)), &units[0])
	q.setUnicode(up, uintptr(len(units)), &units[0])
	q.setFlags(down, 0)
	q.setFlags(up, 0)
	q.postEvent(0, down)
	q.postEvent(0, up)
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}

func (*darwinUDRInputBackend) Close() error { return nil }

var _ desktopruntime.InputBackend = (*darwinUDRInputBackend)(nil)
