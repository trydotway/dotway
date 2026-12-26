package computer

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf16"
	"unsafe"

	"dotway.dev/agent/internal/desktopruntime"
)

type windowsUDRInputBackend struct{}

func NewWindowsUDRInputBackend() desktopruntime.InputBackend {
	return windowsUDRInputBackend{}
}

func NewNativeUDRInputBackend(context.Context) (desktopruntime.InputBackend, error) {
	return NewWindowsUDRInputBackend(), nil
}

func (windowsUDRInputBackend) ID() string { return "windows_sendinput" }

func (windowsUDRInputBackend) Capabilities() desktopruntime.InputBackendCapabilities {
	return desktopruntime.InputBackendCapabilities{
		Move: true, Click: true, Scroll: true, Drag: true,
		KeyChord: true, TypeText: true,
		PhysicalConflictDetection: true,
		AbsolutePointer:           true, ExactTargetFence: true,
		UnicodeText: true, IME: false, MaxTextBytes: 64 << 10,
	}
}

func windowsTargetRect(target desktopruntime.Target) (left, top, right, bottom int, ok bool) {
	if target.Bounds.Width <= 0 || target.Bounds.Height <= 0 {
		return 0, 0, 0, 0, false
	}
	left, top = target.Bounds.X, target.Bounds.Y
	right, bottom = left+target.Bounds.Width, top+target.Bounds.Height
	return left, top, right, bottom, true
}

func windowsTargetContains(target desktopruntime.Target, p desktopruntime.InputPoint) bool {
	left, top, right, bottom, ok := windowsTargetRect(target)
	return ok && p.X >= left && p.X < right && p.Y >= top && p.Y < bottom
}

func windowsUDRBlocked(message string, cause error) error {
	return &desktopruntime.Error{
		Category: "INPUT_BLOCKED_BEFORE_SEND",
		Message:  message,
		Cause:    cause,
	}
}

func windowsUDROutcomeUnknown(message string, cause error) error {
	return &desktopruntime.Error{
		Category: "INPUT_OUTCOME_UNKNOWN",
		Message:  message,
		Cause:    cause,
	}
}

func submitWindowsUDR(events []winInput) (desktopruntime.InputEffectResult, error) {
	if len(events) == 0 {
		return desktopruntime.InputEffectResult{Completed: true}, nil
	}
	size := unsafe.Sizeof(events[0])
	count, _, callErr := sendInput.Call(
		uintptr(len(events)),
		uintptr(unsafe.Pointer(&events[0])),
		size,
	)
	switch {
	case int(count) == len(events):
		return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
	case count == 0:
		if callErr == nil {
			callErr = errors.New("SendInput accepted zero events")
		}
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked(
			"Windows rejected input before any event was accepted; UIPI, desktop policy or session protection may be responsible",
			callErr,
		)
	default:
		return desktopruntime.InputEffectResult{MayHaveDispatched: true}, windowsUDROutcomeUnknown(
			fmt.Sprintf("Windows accepted only %d of %d input events", count, len(events)),
			callErr,
		)
	}
}

func (windowsUDRInputBackend) PhysicalState(ctx context.Context, target desktopruntime.Target) (desktopruntime.PhysicalInputState, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return desktopruntime.PhysicalInputState{}, windowsUDRBlocked("Windows input session is unavailable", err)
	}
	defer end()
	if _, _, _, _, ok := windowsTargetRect(target); !ok {
		return desktopruntime.PhysicalInputState{}, windowsUDRBlocked("Windows input target has invalid bounds", nil)
	}
	buttons := map[string]bool{}
	for name, vk := range map[string]uintptr{"left": 0x01, "right": 0x02, "middle": 0x04} {
		state, _, _ := getAsyncKeyState.Call(vk)
		buttons[name] = state&0x8000 != 0
	}
	modifiers := map[string]bool{}
	for _, held := range []struct {
		name string
		vk   uintptr
	}{{"shift", 0x10}, {"ctrl", 0x11}, {"alt", 0x12}, {"meta", 0x5B}, {"meta", 0x5C}} {
		state, _, _ := getAsyncKeyState.Call(held.vk)
		modifiers[held.name] = modifiers[held.name] || state&0x8000 != 0
	}
	return desktopruntime.PhysicalInputState{Supported: true, Buttons: buttons, Modifiers: modifiers}, nil
}

func (windowsUDRInputBackend) Move(ctx context.Context, target desktopruntime.Target, p desktopruntime.InputPoint) (desktopruntime.InputEffectResult, error) {
	if !windowsTargetContains(target, p) {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("pointer coordinate is outside the authorized target bounds", nil)
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("Windows input session is unavailable", err)
	}
	defer end()
	point := imagePoint(p)
	if err := checkInitialInput(ctx, &point); err != nil {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("input fence rejected pointer move", err)
	}
	ok, _, callErr := setCursor.Call(uintptr(p.X), uintptr(p.Y))
	if ok == 0 {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("SetCursorPos rejected pointer move", callErr)
	}
	return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}

func windowsMouseButtonFlag(button string, down bool) (uint32, bool) {
	switch button {
	case "left":
		if down {
			return 0x0002, true
		}
		return 0x0004, true
	case "right":
		if down {
			return 0x0008, true
		}
		return 0x0010, true
	case "middle":
		if down {
			return 0x0020, true
		}
		return 0x0040, true
	default:
		return 0, false
	}
}

func (windowsUDRInputBackend) Button(ctx context.Context, target desktopruntime.Target, button string, down bool) (desktopruntime.InputEffectResult, error) {
	if _, _, _, _, ok := windowsTargetRect(target); !ok {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("Windows input target has invalid bounds", nil)
	}
	flag, ok := windowsMouseButtonFlag(button, down)
	if !ok {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("unsupported mouse button", nil)
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("Windows input session is unavailable", err)
	}
	defer end()
	if err := checkInitialInput(ctx, nil); err != nil {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("input fence rejected mouse button event", err)
	}
	return submitWindowsUDR([]winInput{{union: mouseInput{flags: flag}}})
}

func (windowsUDRInputBackend) Scroll(ctx context.Context, target desktopruntime.Target, dx, dy int) (desktopruntime.InputEffectResult, error) {
	if _, _, _, _, ok := windowsTargetRect(target); !ok {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("Windows input target has invalid bounds", nil)
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("Windows input session is unavailable", err)
	}
	defer end()
	if err := checkInitialInput(ctx, nil); err != nil {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("input fence rejected scroll", err)
	}
	events := make([]winInput, 0, 2)
	if dx != 0 {
		events = append(events, winInput{union: mouseInput{data: uint32(int32(dx * 120)), flags: 0x1000}})
	}
	if dy != 0 {
		events = append(events, winInput{union: mouseInput{data: uint32(int32(dy * 120)), flags: 0x0800}})
	}
	return submitWindowsUDR(events)
}

// windowsLogicalModifierVK maps the runtime's modifier names. windowsVK lists
// the keys that may end a chord and has no modifiers.
var windowsLogicalModifierVK = map[string]uint16{"ctrl": 0x11, "alt": 0x12, "shift": 0x10, "meta": 0x5B}

func windowsUDRKeyEvent(key string, down bool) (winInput, error) {
	vk, ok := windowsVK[key]
	if !ok {
		vk, ok = windowsLogicalModifierVK[key]
	}
	if !ok {
		return winInput{}, windowsUDRBlocked("logical key is not mapped by the Windows adapter", nil)
	}
	return virtualKeyInput(vk, !down), nil
}

func (windowsUDRInputBackend) Key(ctx context.Context, target desktopruntime.Target, key string, down bool) (desktopruntime.InputEffectResult, error) {
	if _, _, _, _, ok := windowsTargetRect(target); !ok {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("Windows input target has invalid bounds", nil)
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("Windows input session is unavailable", err)
	}
	defer end()
	if err := checkWindowsKeyboard(ctx, false); err != nil {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("input fence rejected key event", err)
	}
	event, err := windowsUDRKeyEvent(key, down)
	if err != nil {
		return desktopruntime.InputEffectResult{}, err
	}
	return submitWindowsUDR([]winInput{event})
}

func (windowsUDRInputBackend) Text(ctx context.Context, target desktopruntime.Target, text string) (desktopruntime.InputEffectResult, error) {
	if _, _, _, _, ok := windowsTargetRect(target); !ok {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("Windows input target has invalid bounds", nil)
	}
	if text == "" {
		return desktopruntime.InputEffectResult{Completed: true}, nil
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("Windows input session is unavailable", err)
	}
	defer end()
	if err := checkWindowsKeyboard(ctx, false); err != nil {
		return desktopruntime.InputEffectResult{}, windowsUDRBlocked("input fence rejected text event", err)
	}
	units := utf16.Encode([]rune(text))
	events := make([]winInput, 0, len(units)*2)
	for _, unit := range units {
		events = append(events, keyboardInput(unit, false), keyboardInput(unit, true))
	}
	return submitWindowsUDR(events)
}

func (windowsUDRInputBackend) Close() error { return nil }
