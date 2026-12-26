package computer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A press through UI Automation asks the program itself to do what the control
// is for. The order and the rule to choose one action, never to try the next
// one after a failure, follow clients/windows/src/uia.rs of Freefall
// (https://github.com/walidboulanouar/freefall, MIT).

const (
	uiaPatternExpand    = 10005
	uiaPatternSelection = 10010
	uiaPatternToggle    = 10015

	uiaPatternAction   = 3 // Invoke, Toggle, Select and Expand are the first method of theirs
	uiaCollapse        = 4
	uiaExpandState     = 5 // get_CurrentExpandCollapseState
	uiaExpanded        = 1
	uiaLegacyDoDefault = 4
	uiaLegacyDefault   = 15 // get_CurrentDefaultAction, its name

	uiaTimeout = 0x80131505 // UIA_E_TIMEOUT
	pressLimit = 5 * time.Second
)

type uiaPress struct {
	name    string
	pattern uintptr
	iid     windows.GUID
	slot    int
}

var uiaPresses = []uiaPress{
	{"invoke", uiaPatternInvoke, uiaInvokeIID, uiaPatternAction},
	{"toggle", uiaPatternToggle, windows.GUID{Data1: 0x94cf8058, Data2: 0x9b8d, Data3: 0x4ab9, Data4: [8]byte{0x8b, 0xfd, 0x4c, 0xd0, 0xa3, 0x3c, 0x8c, 0x70}}, uiaPatternAction},
	{"select", uiaPatternSelection, windows.GUID{Data1: 0xa8efa66a, Data2: 0x0fda, Data3: 0x421a, Data4: [8]byte{0x91, 0x94, 0x38, 0x02, 0x1f, 0x35, 0x78, 0xea}}, uiaPatternAction},
	{"expand", uiaPatternExpand, windows.GUID{Data1: 0x619be086, Data2: 0x1f4e, Data3: 0x4ee4, Data4: [8]byte{0xba, 0xfa, 0x21, 0x01, 0x28, 0x73, 0x87, 0x30}}, uiaPatternAction},
	{"default action", uiaPatternLegacy, uiaLegacyIID, uiaLegacyDoDefault}, // old controls without any of the others
}

var _ ControlPresser = winDesktop{}

func (winDesktop) PressControl(ctx context.Context, w Window, c Control) (string, error) {
	how := ""
	if WorkWindow(ctx) != "" {
		release, _ := keepFront()
		defer func() {
			_ = wait(ctx, pressTime)
			release()
		}()
	}
	_, err := askControls(ctx, pressLimit, func(ctx context.Context, client, _ *uiaObject) ([]Control, error) {
		var err error
		how, err = pressControl(ctx, client, w, c)
		return nil, err
	})
	return how, err
}

func pressControl(ctx context.Context, client *uiaObject, w Window, want Control) (string, error) {
	if want.Role == "edit" {
		return "", ErrNoPress
	}
	text := want.Name
	if strings.HasPrefix(text, "…") {
		text = ""
	}
	how, tried := "", false
	err := eachControl(ctx, client, w, text, func(o *uiaObject, c Control) (bool, error) {
		if c.ID != want.ID || c.Role != want.Role || c.PID != want.PID {
			return false, nil
		}
		tried = true
		if allowed, err := o.provenNonPassword(ctx); err != nil || !allowed {
			return true, errors.Join(ErrNoPress, err)
		}
		var err error
		if hwnd, err := windowsHandleOf(w.WindowID); err == nil && !c.Bounds.Empty() {
			showPointer(ctx, hwnd, c.Bounds.Min.Add(c.Bounds.Size().Div(2)), pointerClicks)
		}
		how, err = pressElement(ctx, o)
		return true, err
	})
	if err == nil && !tried {
		err = ErrSemanticStale
	}
	return how, err
}

// pressElement chooses one action and does it.
func pressElement(ctx context.Context, o *uiaObject) (string, error) {
	for _, press := range uiaPresses {
		pattern, err := o.interfaceAt(ctx, uiaGetCurrentPatternAs, press.pattern, uintptr(unsafe.Pointer(&press.iid)))
		if err != nil && ctx.Err() != nil {
			return "", fmt.Errorf("%w: %w", ErrInputNotSent, err)
		}
		if err != nil || pattern == nil {
			continue
		}
		defer pattern.release()
		name, slot := press.name, press.slot
		if press.pattern == uiaPatternExpand {
			var state int32
			if pattern.out(ctx, uiaExpandState, unsafe.Pointer(&state)) == nil && state == uiaExpanded {
				name, slot = "collapse", uiaCollapse
			}
		}
		if press.pattern == uiaPatternLegacy {
			if action, err := pattern.stringAt(ctx, uiaLegacyDefault, SemanticMaxLabelBytes); err != nil || action == "" {
				continue
			}
		}
		// The person can take over until the last moment.
		if err := checkInitialInput(ctx, nil); err != nil {
			return "", err
		}
		err = pattern.call(ctx, slot)
		// The program can stay in the action until a dialog is closed.
		if err != nil && strings.Contains(err.Error(), fmt.Sprintf("0x%08x", uint32(uiaTimeout))) {
			return name + ", still busy", nil
		}
		return name, err
	}
	return "", ErrNoPress
}
