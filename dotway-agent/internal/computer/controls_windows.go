package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"slices"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	uiaElementFromPoint  = 7
	uiaGetFocusedElement = 8
	uiaParentElement     = 3 // IUIAutomationTreeWalker

	controlLevels = 5

	uiaCreatePropertyConditionEx = 24 // IUIAutomation
	uiaFindAllBuildCache         = 8  // IUIAutomationElement
	uiaArrayLength               = 3  // IUIAutomationElementArray
	uiaArrayElement              = 4

	uiaDescendants    = 4
	uiaIgnoreCase     = 1
	uiaMatchSubstring = 2 // since Windows 10 1809
)

var uiaSysAllocString = uiaOleAut.NewProc("SysAllocStringLen")

var controlPressable = []string{"button", "link", "menu_item", "list_item", "tab_item", "check_box", "radio_button", "combo_box", "edit"}

var (
	_ ControlProber = winDesktop{}
	_ ControlFinder = winDesktop{}
	_ DisplayKeeper = winDesktop{}
)

type controlQuestion struct {
	ctx    context.Context
	ask    func(ctx context.Context, client, walker *uiaObject) ([]Control, error)
	answer chan controlAnswer
}

type controlAnswer struct {
	controls []Control
	err      error
}

var (
	controlQuestions = make(chan controlQuestion)
	controlWorker    sync.Once
)

func (winDesktop) ControlAt(ctx context.Context, p image.Point) (Control, error) {
	if WorkWindow(ctx) != "" {
		root, err := workHandle(ctx)
		if err != nil {
			return Control{}, err
		}
		if !onTopAt(ctx, root, p) {
			return Control{}, ErrBehind
		}
	}
	return askControl(ctx, &p)
}

func (winDesktop) ControlsNamed(ctx context.Context, w Window, text string) ([]Control, error) {
	return askControls(ctx, controlFindLimit, func(ctx context.Context, client, _ *uiaObject) ([]Control, error) {
		return controlsNamed(ctx, client, w, text)
	})
}

func (winDesktop) FocusedControl(ctx context.Context) (Control, error) {
	return askControl(ctx, nil)
}

func askControl(ctx context.Context, p *image.Point) (Control, error) {
	found, err := askControls(ctx, ControlLimit, func(ctx context.Context, client, walker *uiaObject) ([]Control, error) {
		c, err := controlOf(ctx, client, walker, p)
		return []Control{c}, err
	})
	if len(found) == 0 {
		return Control{}, err
	}
	return found[0], err
}

func askControls(ctx context.Context, limit time.Duration, ask func(ctx context.Context, client, walker *uiaObject) ([]Control, error)) ([]Control, error) {
	controlWorker.Do(func() { go answerControls() })
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	q := controlQuestion{ctx, ask, make(chan controlAnswer, 1)}
	select {
	case controlQuestions <- q:
	case <-ctx.Done(): // a program that hangs still has the worker
		return nil, fmt.Errorf("%w: UI Automation is busy", ErrUnavailable)
	}
	select {
	case a := <-q.answer:
		return a.controls, a.err
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: UI Automation did not answer", ErrUnavailable)
	}
}

// answerControls keeps one client open on one thread. Browsers build their
// tree of controls for the first question, so later ones find it ready.
func answerControls() {
	runtime.LockOSThread()
	var client, walker *uiaObject
	open := func(ctx context.Context) error {
		if client != nil {
			return nil
		}
		var c *uiaObject
		status, _, _ := uiaCoCreate.Call(uintptr(unsafe.Pointer(&uiaCLSID)), 0, 1,
			uintptr(unsafe.Pointer(&uiaClientIID)), uintptr(unsafe.Pointer(&c)))
		err := uiaHRESULT("CoCreateInstance", status)
		if err == nil && c == nil {
			err = ErrUnavailable
		}
		if err == nil {
			err = configureUIA(ctx, c)
		}
		var w *uiaObject
		if err == nil {
			if w, err = c.interfaceAt(ctx, uiaRawViewWalker); err == nil && w == nil {
				err = ErrUnavailable
			}
		}
		if err != nil {
			c.release()
			return err
		}
		client, walker = c, w
		return nil
	}
	status, _, _ := uiaCoInitialize.Call(0, 0) // COINIT_MULTITHREADED
	broken := uiaHRESULT("CoInitializeEx", status)
	for q := range controlQuestions {
		a := controlAnswer{err: broken}
		if a.err == nil {
			a.err = open(q.ctx)
		}
		if a.err == nil {
			a.controls, a.err = q.ask(q.ctx, client, walker)
		}
		q.answer <- a
	}
}

func controlOf(ctx context.Context, client, walker *uiaObject, p *image.Point) (Control, error) {
	end, err := beginWindows(ctx) // screen pixels need the right DPI awareness
	if err != nil {
		return Control{}, err
	}
	defer end()
	var element *uiaObject
	if p == nil {
		element, err = client.interfaceAt(ctx, uiaGetFocusedElement)
	} else {
		at := uint64(uint32(p.X)) | uint64(uint32(p.Y))<<32
		element, err = client.interfaceAt(ctx, uiaElementFromPoint, uintptr(at))
	}
	if err != nil {
		return Control{}, err
	}
	if element == nil {
		return Control{}, ErrUnavailable
	}
	defer func() { element.release() }()
	found, err := describeControl(ctx, element)
	if err != nil || p == nil || slices.Contains(controlPressable, found.Role) {
		return found, err
	}
	// The words or the picture on a button are controls of their own.
	for around, level := found, 0; level < controlLevels; level++ {
		parent, err := walker.interfaceAt(ctx, uiaParentElement, uintptr(unsafe.Pointer(element)))
		if err != nil || parent == nil {
			break
		}
		element.release()
		element = parent
		if around, err = describeControl(ctx, element); err != nil {
			break
		}
		if slices.Contains(controlPressable, around.Role) {
			if around.Name == "" {
				around.Name = found.Name
			}
			return around, nil
		}
		if around.Role == "document" || around.Role == "window" {
			break
		}
	}
	return found, nil
}

func controlRole(kind int32) string {
	switch kind {
	case 50031: // split button
		return "button"
	case 50006:
		return "image"
	case 50024:
		return "tree_item"
	}
	return uiaRole(kind)
}

// controlsNamed lets the program search its own tree, which takes one answer
// where a walk through the tree takes one for each control.
func controlsNamed(ctx context.Context, client *uiaObject, w Window, text string) ([]Control, error) {
	var found []Control
	err := eachControl(ctx, client, w, text, func(_ *uiaObject, c Control) (bool, error) {
		found = append(found, c)
		return false, nil
	})
	return found, err
}

// eachControl visits what controlsNamed lists. The element is valid only during
// the visit.
func eachControl(ctx context.Context, client *uiaObject, w Window, text string, visit func(*uiaObject, Control) (bool, error)) error {
	_, err := eachControlUpTo(ctx, client, w, text, controlFindMost, false, visit)
	return err
}

// eachControlUpTo visits at most so many controls, in the order of the tree. It
// tells whether these were all of them that have a place on the screen. Firefox
// has many without a name property; nameless visits these, too.
func eachControlUpTo(ctx context.Context, client *uiaObject, w Window, text string, most int, nameless bool, visit func(*uiaObject, Control) (bool, error)) (complete bool, err error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return false, err
	}
	defer end()
	hwnd, err := workHandle(ctx)
	if err != nil {
		return false, err
	}
	if now, err := describeWindowsWindow(hwnd, false); err != nil || w.WindowID == "" || now.WindowID != w.WindowID {
		return false, fmt.Errorf("%w: another window came to the front", ErrWindowChanging)
	}
	root, err := client.interfaceAt(ctx, uiaElementFromHandle, hwnd)
	if err != nil {
		return false, err
	}
	defer root.release()
	cache := newUIACacheRequest(ctx, client)
	defer cache.release()
	if root == nil || cache == nil {
		return false, ErrUnavailable
	}
	// A VARIANT is larger than two registers, so it is passed by its address.
	property, value, flags := uintptr(uiaPropOffscreen), uiaVariant{kind: uiaVarBool}, uintptr(0)
	if wide := utf16.Encode([]rune(text)); len(wide) > 0 {
		label, _, _ := uiaSysAllocString.Call(uintptr(unsafe.Pointer(&wide[0])), uintptr(len(wide)))
		if label == 0 {
			return false, ErrUnavailable
		}
		defer uiaSysFreeString.Call(label)
		property, value, flags = uiaPropName, uiaVariant{kind: uiaVarBSTR, data: [2]uintptr{label}}, uiaIgnoreCase|uiaMatchSubstring
	}
	condition, err := client.interfaceAt(ctx, uiaCreatePropertyConditionEx, property, uintptr(unsafe.Pointer(&value)), flags)
	if err != nil {
		return false, err
	}
	defer condition.release()
	if err := client.call(ctx, uiaPutTransactionTimeout, uintptr(controlFindLimit.Milliseconds())); err != nil {
		return false, err
	}
	defer client.call(context.WithoutCancel(ctx), uiaPutTransactionTimeout, uiaCallTimeoutMS)
	list, err := root.interfaceAt(ctx, uiaFindAllBuildCache, uiaDescendants, uintptr(unsafe.Pointer(condition)), uintptr(unsafe.Pointer(cache)))
	if err != nil || list == nil {
		return false, err
	}
	defer list.release()
	var count int32
	if err := list.out(ctx, uiaArrayLength, unsafe.Pointer(&count)); err != nil {
		return false, err
	}
	complete = int(count) <= most
	for i := range min(int(count), most) {
		item, err := list.interfaceAt(ctx, uiaArrayElement, uintptr(i))
		if err != nil || item == nil {
			return false, errors.Join(ErrSemanticStale, err)
		}
		stop := false
		c, err := cachedControl(ctx, item, text)
		if nameless && errors.Is(err, errNoName) {
			err = nil
		}
		if err == nil {
			stop, err = visit(item, c)
		} else if lost := !errors.Is(err, errNoBox) && !errors.Is(err, errNoName); ctx.Err() == nil { // it went away, or has no place or no name
			item.release()
			complete = complete && !lost
			continue
		}
		item.release()
		if stop || err != nil {
			return false, err
		}
	}
	return complete, nil
}

var (
	// errNoBox says that a program gives no rectangle for a control, as
	// browsers do for the parts of a page that only hold others.
	errNoBox = errors.New("the control has no place on the screen")
	// errNoName comes with all the rest of a control.
	errNoName = errors.New("the control has no name property")
)

func cachedControl(ctx context.Context, o *uiaObject, text string) (Control, error) {
	var c Control
	var kind, pid int32
	var err error
	if c.ID, err = o.cachedRuntimeID(ctx); err != nil {
		return c, err
	}
	if c.Bounds, err = o.cachedRect(ctx); errors.Is(err, errUIACacheMiss) {
		return c, errNoBox
	} else if err != nil {
		return c, err
	}
	if kind, err = o.cachedInt32(ctx, uiaPropControlType); err != nil {
		return c, err
	}
	if pid, err = o.cachedInt32(ctx, uiaPropProcessID); err != nil {
		return c, err
	}
	if c.Hidden, err = o.cachedBool(ctx, uiaPropOffscreen); err != nil {
		return c, err
	}
	c.PID, c.Role = int(pid), controlRole(kind)
	c.Name, err = o.cachedString(ctx, uiaPropName, ControlMaxNameBytes)
	if errors.Is(err, errUIAStringLimit) { // a very long text with these words
		c.Name, err = "… "+text+" …", nil
	} else if errors.Is(err, errUIACacheMiss) {
		c.Name, err = "", errNoName
	}
	return c, err
}

func describeControl(ctx context.Context, o *uiaObject) (Control, error) {
	var c Control
	var rect winRect
	var pid uint32
	var kind int32
	var err error
	if c.ID, err = o.runtimeID(ctx); err != nil {
		return c, err
	}
	if err = o.out(ctx, uiaCurrentRectangle, unsafe.Pointer(&rect)); err != nil {
		return c, err
	}
	if rect.left < rect.right && rect.top < rect.bottom {
		c.Bounds = rect.image()
	}
	if err = o.out(ctx, uiaCurrentProcessID, unsafe.Pointer(&pid)); err != nil {
		return c, err
	}
	if err = o.out(ctx, uiaCurrentControlType, unsafe.Pointer(&kind)); err != nil {
		return c, err
	}
	c.PID, c.Role = int(pid), controlRole(kind)
	c.Name, err = o.stringAt(ctx, uiaCurrentName, SemanticMaxLabelBytes)
	if errors.Is(err, errUIAStringLimit) { // a paragraph, no label
		c.Name, err = "", nil
	}
	return c, err
}
