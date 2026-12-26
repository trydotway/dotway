//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"

	"dotway.dev/agent/internal/desktopruntime"
	"github.com/jezek/xgb/xproto"
)

type x11UDRInputBackend struct{}

func NewX11UDRInputBackend() desktopruntime.InputBackend { return x11UDRInputBackend{} }

func NewNativeUDRInputBackend(ctx context.Context) (desktopruntime.InputBackend, error) {
	if waylandSession() {
		// Do not open a user-consent portal session merely because an Agent
		// process started with an engineering feature flag. The explicit
		// OpenWaylandUDRInputBackend entry point is reserved for an actual
		// authorized action flow after native T011-150 qualification.
		return nil, fmt.Errorf("%w: Wayland UDR input requires an action-bound RemoteDesktop consent flow", ErrUnavailable)
	}
	return NewX11UDRInputBackend(), nil
}

func (x11UDRInputBackend) ID() string { return "x11_xtest" }

func (x11UDRInputBackend) Capabilities() desktopruntime.InputBackendCapabilities {
	return desktopruntime.InputBackendCapabilities{
		Move: true, Click: true, Scroll: true, Drag: true,
		KeyChord: true, TypeText: true,
		PhysicalConflictDetection: true,
		AbsolutePointer:           true, ExactTargetFence: true,
		UnicodeText: false, IME: false, MaxTextBytes: 64 << 10,
	}
}

func x11UDRTargetContains(target desktopruntime.Target, p desktopruntime.InputPoint) bool {
	return target.Bounds.Width > 0 && target.Bounds.Height > 0 &&
		p.X >= target.Bounds.X && p.X < target.Bounds.X+target.Bounds.Width &&
		p.Y >= target.Bounds.Y && p.Y < target.Bounds.Y+target.Bounds.Height
}

func x11UDRBlocked(message string, cause error) error {
	return &desktopruntime.Error{Category: "INPUT_BLOCKED_BEFORE_SEND", Message: message, Cause: cause}
}

func x11UDRUnknown(message string, cause error) error {
	return &desktopruntime.Error{Category: "INPUT_OUTCOME_UNKNOWN", Message: message, Cause: cause}
}

func (x11UDRInputBackend) withClient(ctx context.Context, fn func(*xClient) (desktopruntime.InputEffectResult, error)) (desktopruntime.InputEffectResult, error) {
	x, err := openInput(ctx)
	if err != nil {
		return desktopruntime.InputEffectResult{}, x11UDRBlocked("authorized X11/XTEST session is unavailable", err)
	}
	defer x.close()
	return fn(x)
}

func (b x11UDRInputBackend) PhysicalState(ctx context.Context, target desktopruntime.Target) (desktopruntime.PhysicalInputState, error) {
	x, err := openInput(ctx)
	if err != nil {
		return desktopruntime.PhysicalInputState{}, x11UDRBlocked("authorized X11/XTEST session is unavailable", err)
	}
	defer x.close()
	pointer, err := xproto.QueryPointer(x.conn, x.root).Reply()
	if err != nil {
		return desktopruntime.PhysicalInputState{}, x11UDRBlocked("X11 pointer state query failed", err)
	}
	return desktopruntime.PhysicalInputState{
		Supported: true,
		Buttons: map[string]bool{
			"left":   pointer.Mask&0x0100 != 0,
			"middle": pointer.Mask&0x0200 != 0,
			"right":  pointer.Mask&0x0400 != 0,
		},
		Modifiers: map[string]bool{
			"shift": pointer.Mask&0x0001 != 0,
			"ctrl":  pointer.Mask&0x0004 != 0,
			"alt":   pointer.Mask&0x0008 != 0,
			"meta":  pointer.Mask&0x0040 != 0,
		},
	}, nil
}

func (b x11UDRInputBackend) Move(ctx context.Context, target desktopruntime.Target, p desktopruntime.InputPoint) (desktopruntime.InputEffectResult, error) {
	if !x11UDRTargetContains(target, p) || p.X < -32768 || p.X > 32767 || p.Y < -32768 || p.Y > 32767 {
		return desktopruntime.InputEffectResult{}, x11UDRBlocked("pointer coordinate is outside the authorized X11 target", nil)
	}
	return b.withClient(ctx, func(x *xClient) (desktopruntime.InputEffectResult, error) {
		point := image.Pt(p.X, p.Y)
		if err := checkInitialInput(ctx, &point); err != nil {
			return desktopruntime.InputEffectResult{}, x11UDRBlocked("input fence rejected X11 pointer move", err)
		}
		if err := x.input(xproto.MotionNotify, 0, point); err != nil {
			return desktopruntime.InputEffectResult{}, x11UDRBlocked("XTEST pointer move failed before completion", err)
		}
		return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
	})
}

func x11ButtonDetail(button string) (byte, bool) {
	switch button {
	case "left":
		return 1, true
	case "middle":
		return 2, true
	case "right":
		return 3, true
	default:
		return 0, false
	}
}

func (b x11UDRInputBackend) Button(ctx context.Context, target desktopruntime.Target, button string, down bool) (desktopruntime.InputEffectResult, error) {
	detail, ok := x11ButtonDetail(button)
	if !ok {
		return desktopruntime.InputEffectResult{}, x11UDRBlocked("unsupported X11 mouse button", nil)
	}
	return b.withClient(ctx, func(x *xClient) (desktopruntime.InputEffectResult, error) {
		if err := checkInitialInput(ctx, nil); err != nil {
			return desktopruntime.InputEffectResult{}, x11UDRBlocked("input fence rejected X11 mouse button", err)
		}
		kind := byte(xproto.ButtonRelease)
		if down {
			kind = xproto.ButtonPress
		}
		if err := x.input(kind, detail, image.Point{}); err != nil {
			return desktopruntime.InputEffectResult{}, x11UDRBlocked("XTEST mouse button dispatch failed", err)
		}
		return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
	})
}

func (b x11UDRInputBackend) Scroll(ctx context.Context, target desktopruntime.Target, dx, dy int) (desktopruntime.InputEffectResult, error) {
	return b.withClient(ctx, func(x *xClient) (desktopruntime.InputEffectResult, error) {
		dispatched := false
		for _, axis := range []struct {
			ticks    int
			pos, neg byte
		}{{dy, 4, 5}, {dx, 7, 6}} {
			detail := axis.pos
			ticks := axis.ticks
			if ticks < 0 {
				detail, ticks = axis.neg, -ticks
			}
			for i := 0; i < ticks; i++ {
				if err := checkInput(ctx, nil); err != nil {
					if dispatched {
						return desktopruntime.InputEffectResult{MayHaveDispatched: true}, x11UDRUnknown("X11 scroll fence changed after partial dispatch", err)
					}
					return desktopruntime.InputEffectResult{}, x11UDRBlocked("input fence rejected X11 scroll", err)
				}
				if err := x.input(xproto.ButtonPress, detail, image.Point{}); err != nil {
					if dispatched {
						return desktopruntime.InputEffectResult{MayHaveDispatched: true}, x11UDRUnknown("X11 scroll failed after partial dispatch", err)
					}
					return desktopruntime.InputEffectResult{}, x11UDRBlocked("XTEST scroll press failed", err)
				}
				dispatched = true
				if err := x.input(xproto.ButtonRelease, detail, image.Point{}); err != nil {
					return desktopruntime.InputEffectResult{MayHaveDispatched: true}, x11UDRUnknown("X11 scroll release could not be confirmed", err)
				}
			}
		}
		return desktopruntime.InputEffectResult{MayHaveDispatched: dispatched, Completed: true}, nil
	})
}

func x11LogicalKeysym(key string) (xproto.Keysym, bool) {
	if sym, ok := x11Keysyms[key]; ok {
		return sym, true
	}
	switch key {
	case "ctrl":
		return 0xffe3, true
	case "alt":
		return 0xffe9, true
	case "shift":
		return 0xffe1, true
	case "meta":
		return 0xffeb, true
	default:
		return 0, false
	}
}

func (b x11UDRInputBackend) Key(ctx context.Context, target desktopruntime.Target, key string, down bool) (desktopruntime.InputEffectResult, error) {
	sym, ok := x11LogicalKeysym(key)
	if !ok {
		return desktopruntime.InputEffectResult{}, x11UDRBlocked("logical key is unavailable in the X11 adapter", nil)
	}
	return b.withClient(ctx, func(x *xClient) (desktopruntime.InputEffectResult, error) {
		codes, err := x.keycodes(sym)
		if err != nil {
			return desktopruntime.InputEffectResult{}, x11UDRBlocked("logical key is unavailable in the active X11 layout", err)
		}
		if err := checkInitialInput(ctx, nil); err != nil {
			return desktopruntime.InputEffectResult{}, x11UDRBlocked("input fence rejected X11 key event", err)
		}
		kind := byte(xproto.KeyRelease)
		if down {
			kind = xproto.KeyPress
		}
		if err := x.input(kind, codes[sym], image.Point{}); err != nil {
			return desktopruntime.InputEffectResult{}, x11UDRBlocked("XTEST key dispatch failed", err)
		}
		return desktopruntime.InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
	})
}

func (b x11UDRInputBackend) Text(ctx context.Context, target desktopruntime.Target, text string) (desktopruntime.InputEffectResult, error) {
	if text == "" {
		return desktopruntime.InputEffectResult{Completed: true}, nil
	}
	return b.withClient(ctx, func(x *xClient) (desktopruntime.InputEffectResult, error) {
		keys, shift, err := x.textKeys(text)
		if err != nil {
			return desktopruntime.InputEffectResult{}, x11UDRBlocked("text is unavailable in the active X11 keyboard layout", err)
		}
		dispatched := false
		for _, key := range keys {
			if err := checkInput(ctx, nil); err != nil {
				if dispatched {
					return desktopruntime.InputEffectResult{MayHaveDispatched: true}, x11UDRUnknown("X11 text fence changed after partial dispatch", err)
				}
				return desktopruntime.InputEffectResult{}, x11UDRBlocked("input fence rejected X11 text", err)
			}
			if err := x.typeKey(key, shift); err != nil {
				if dispatched {
					return desktopruntime.InputEffectResult{MayHaveDispatched: true}, x11UDRUnknown("X11 text failed after partial dispatch", err)
				}
				return desktopruntime.InputEffectResult{MayHaveDispatched: true}, x11UDRUnknown("X11 text first character outcome is uncertain", err)
			}
			dispatched = true
		}
		return desktopruntime.InputEffectResult{MayHaveDispatched: dispatched, Completed: true}, nil
	})
}

func (x11UDRInputBackend) Close() error { return nil }

var _ desktopruntime.InputBackend = x11UDRInputBackend{}
var _ = errors.Is
