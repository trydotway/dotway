package computer

import (
	"context"
	"image"
	"unsafe"
)

const (
	coverMost = 6000 // controls in sight; with more the answer is no

	uiaGetCurrentValue = 10    // IUIAutomationElement::GetCurrentPropertyValue
	uiaPropAriaRole    = 30101 // UIA_AriaRolePropertyId

	// chromiumPageClass is the child window in which Chromium shows a page.
	// What the browser itself shows over a page has a window of its own.
	chromiumPageClass = "Chrome_RenderWidgetHostHWND"
)

var _ CoverJudge = winDesktop{}

func (winDesktop) InFront(ctx context.Context, w Window, c, under Control, p image.Point) (bool, error) {
	answer := make(chan bool, 1) // a late answer must not touch this call
	_, err := askControls(ctx, controlFindLimit, func(ctx context.Context, client, walker *uiaObject) ([]Control, error) {
		v, err := coverViewAt(ctx, client, walker, w, c, under, p)
		answer <- err == nil && v.inFront()
		return nil, err
	})
	if err != nil {
		return false, err
	}
	return <-answer, nil
}

// frontAt tells whose window Windows shows at p, seen from the window root.
func frontAt(ctx context.Context, root uintptr, pid int, p image.Point) (placeOwner, image.Rectangle) {
	end, err := beginWindows(ctx)
	if err != nil {
		return frontOther, image.Rectangle{}
	}
	defer end()
	hwnd, _, _ := windowFromPoint.Call(packPoint(p))
	top, _, _ := getAncestor.Call(hwnd, 2) // GA_ROOT
	if top == 0 {
		return frontOther, image.Rectangle{}
	}
	if top == root {
		if windowsClassName(hwnd) == chromiumPageClass {
			return frontPage, image.Rectangle{}
		}
		return frontOther, image.Rectangle{}
	}
	var owner uint32
	windowThreadProcess.Call(top, uintptr(unsafe.Pointer(&owner)))
	rootOwner, _, _ := getAncestor.Call(top, 3) // GA_ROOTOWNER
	var bounds winRect
	if ok, _, _ := windowRect.Call(top, uintptr(unsafe.Pointer(&bounds))); ok == 0 || int(owner) != pid || rootOwner != root {
		return frontOther, image.Rectangle{}
	}
	return frontPanel, bounds.image()
}

func coverViewAt(ctx context.Context, client, walker *uiaObject, w Window, target, under Control, p image.Point) (coverView, error) {
	v := coverView{point: p, target: target.ID, under: under.ID, nodes: map[string]coverNode{}}
	if target.ID == "" || under.ID == "" || target.PID != under.PID || target.PID != w.PID || !p.In(target.Bounds) {
		return v, nil
	}
	root, err := workHandle(ctx)
	if err != nil {
		return v, err
	}
	if v.front, v.panel = frontAt(ctx, root, target.PID, p); v.front == frontOther {
		return v, nil
	}
	v.complete, err = eachControlUpTo(ctx, client, w, "", coverMost, true, func(o *uiaObject, c Control) (bool, error) {
		if !p.In(c.Bounds) {
			return false, nil
		}
		v.holds = append(v.holds, c.ID)
		if c.ID == target.ID {
			var err error
			if v.framework, err = o.stringAt(ctx, uiaCurrentFramework, SemanticMaxLabelBytes); err != nil {
				return true, err
			}
		}
		return false, v.readAround(ctx, walker, o)
	})
	if err != nil {
		return coverView{}, err
	}
	if focus, err := client.interfaceAt(ctx, uiaGetFocusedElement); err == nil && focus != nil {
		defer focus.release()
		if v.focus, err = focus.runtimeID(ctx); err == nil {
			err = v.readAround(ctx, walker, focus)
		}
		if err != nil {
			v.focus = ""
		}
	}
	return v, nil
}

// readAround adds o and what holds it in the tree, up to its page or to what is
// already known.
func (v *coverView) readAround(ctx context.Context, walker, o *uiaObject) error {
	at, below := o, ""
	defer func() {
		if at != o {
			at.release()
		}
	}()
	for range coverLevels {
		id, err := at.runtimeID(ctx)
		if err != nil {
			return err
		}
		if below != "" {
			child := v.nodes[below]
			child.parent = id
			v.nodes[below] = child
		}
		if _, known := v.nodes[id]; known {
			return nil
		}
		var node coverNode
		var rect winRect
		var kind int32
		if err := at.out(ctx, uiaCurrentRectangle, unsafe.Pointer(&rect)); err != nil {
			return err
		}
		if rect.left < rect.right && rect.top < rect.bottom {
			node.box = rect.image()
		}
		if err := at.out(ctx, uiaCurrentControlType, unsafe.Pointer(&kind)); err != nil {
			return err
		}
		if node.aria, err = at.ariaRole(ctx); err != nil {
			return err
		}
		node.page = controlRole(kind) == "document"
		v.nodes[id] = node
		if node.page {
			return nil
		}
		parent, err := walker.interfaceAt(ctx, uiaParentElement, uintptr(unsafe.Pointer(at)))
		if err != nil || parent == nil {
			return err
		}
		if at != o {
			at.release()
		}
		at, below = parent, id
	}
	return ErrUnavailable
}

// ariaRole is empty for a control that has none.
func (o *uiaObject) ariaRole(ctx context.Context) (string, error) {
	var result uiaVariant
	err := o.out(ctx, uiaGetCurrentValue, unsafe.Pointer(&result), uiaPropAriaRole)
	defer uiaVariantClear.Call(uintptr(unsafe.Pointer(&result)))
	if err != nil || result.kind != uiaVarBSTR {
		return "", err
	}
	return bstrString(*(**uint16)(unsafe.Pointer(&result.data[0])), SemanticMaxLabelBytes)
}
