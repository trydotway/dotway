package computer

import (
	"context"
	"errors"
	"image"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Windows backend exposes this qualified read-only reader. The separate
// UIA invoker remains qualification-gated.
type windowsUIAReader struct{}

var (
	_             SemanticReader = windowsUIAReader{}
	uiaReaderSlot                = make(chan struct{}, 1)
)

func (windowsUIAReader) FindElements(ctx context.Context, owner Window, query SemanticQuery, authorize func() error) ([]SemanticElement, error) {
	if err := validateSemanticQuery(query); err != nil {
		return nil, err
	}
	return runSemanticReadWithin(ctx, uiaReaderSlot, query.Timeout(), func(ctx context.Context) ([]SemanticElement, error) {
		for attempt := 0; attempt < 2; attempt++ {
			tree, root, cleanup, err := openUIATree(ctx, owner, authorize)
			if err == nil {
				var elements []SemanticElement
				if useUIAExactEdit(owner, query) {
					elements, err = findExactUIAEdits(ctx, root, query)
				} else {
					elements, err = findSemanticTree(ctx, root, query)
				}
				if err == nil {
					_, err = tree.window(ctx)
				}
				cleanup()
				if err == nil {
					return elements, nil
				}
			}
			if !errors.Is(err, ErrSemanticStale) || attempt != 0 {
				return nil, err
			}
		}
		return nil, ErrUnavailable
	})
}

func (windowsUIAReader) ReadElement(ctx context.Context, owner Window, query SemanticQuery, expected SemanticElement, authorize func() error) (SemanticValue, error) {
	if err := validateSemanticQuery(query); err != nil {
		return SemanticValue{}, err
	}
	return runSemanticReadWithin(ctx, uiaReaderSlot, query.Timeout(), func(ctx context.Context) (SemanticValue, error) {
		for attempt := 0; attempt < 2; attempt++ {
			tree, root, cleanup, err := openUIATree(ctx, owner, authorize)
			if err == nil {
				var value SemanticValue
				if useUIAExactEdit(owner, query) {
					value, err = readExactUIAEdit(ctx, root, query, expected)
				} else {
					value, err = readSemanticTree(ctx, root, query, expected)
				}
				if err == nil {
					_, err = tree.window(ctx)
				}
				cleanup()
				if err == nil {
					return value, nil
				}
			}
			if !errors.Is(err, ErrSemanticStale) || attempt != 0 {
				return SemanticValue{}, err
			}
		}
		return SemanticValue{}, ErrUnavailable
	})
}

type uiaTree struct {
	expected  Window
	hwnd      uintptr
	walker    *uiaObject
	client    *uiaObject // borrowed from openUIATree; same COM apartment/lifetime
	cache     *uiaObject // nil when the provider cannot cache (T1316)
	authorize func() error
}

type uiaNode struct {
	object *uiaObject
	tree   *uiaTree
	cached bool // object was returned with the tree's cache request filled
}

// focusWindowsUIA is an activation fallback for an already resolved native
// HWND. It never searches UI Automation for a target: the caller supplies the
// exact window identity, which is revalidated and reauthorized immediately
// before and after SetFocus.
func focusWindowsUIA(ctx context.Context, hwnd uintptr, expected Window, authorize func(Window) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if hwnd == 0 || !expected.Controllable || expected.WindowID == "" ||
		expected.ScopeID == "" || expected.RootOwnerID == "" || expected.ProcessName == "" || expected.PID <= 0 {
		return ErrScopeDenied
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return err
	}
	defer end()

	check := func() error {
		actual, err := describeWindowsWindow(hwnd, false)
		if err != nil {
			return err
		}
		if !SameSemanticWindow(expected, actual) {
			return ErrScopeDenied
		}
		if authorize != nil {
			return authorize(actual)
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}

	coStatus, _, _ := uiaCoInitialize.Call(0, 0) // COINIT_MULTITHREADED
	if err := uiaHRESULT("CoInitializeEx", coStatus); err != nil {
		return err
	}
	defer uiaCoUninitialize.Call()

	var client *uiaObject
	coStatus, _, _ = uiaCoCreate.Call(uintptr(unsafe.Pointer(&uiaCLSID)), 0, 1,
		uintptr(unsafe.Pointer(&uiaClientIID)), uintptr(unsafe.Pointer(&client)))
	if err := uiaHRESULT("CoCreateInstance", coStatus); err != nil {
		client.release()
		return err
	}
	if client == nil {
		return ErrUnavailable
	}
	defer client.release()
	if err := configureUIA(ctx, client); err != nil {
		return err
	}
	root, err := client.interfaceAt(ctx, uiaElementFromHandle, hwnd)
	if err != nil || root == nil {
		if err == nil {
			err = ErrUnavailable
		}
		return err
	}
	defer root.release()
	if err := check(); err != nil {
		return err
	}
	if err := root.call(ctx, uiaSetFocus); err != nil {
		return err
	}
	return check()
}

func openUIATree(ctx context.Context, expected Window, authorize func() error) (*uiaTree, uiaNode, func(), error) {
	var root uiaNode
	end, err := beginWindows(ctx)
	if err != nil {
		return nil, root, nil, err
	}
	hwnd, err := workHandle(ctx)
	if err != nil {
		end()
		return nil, root, nil, err
	}
	tree := &uiaTree{expected: expected, hwnd: hwnd, authorize: authorize}
	if _, err := tree.window(ctx); err != nil {
		end()
		return nil, root, nil, err
	}

	// Keep the MTA and all its interface releases on this worker's OS thread.
	coStatus, _, _ := uiaCoInitialize.Call(0, 0) // COINIT_MULTITHREADED
	if err := uiaHRESULT("CoInitializeEx", coStatus); err != nil {
		end()
		return nil, root, nil, err
	}
	var client *uiaObject
	cleanup := func() {
		root.object.release()
		tree.walker.release()
		tree.cache.release()
		client.release()
		uiaCoUninitialize.Call()
		end()
	}
	coStatus, _, _ = uiaCoCreate.Call(uintptr(unsafe.Pointer(&uiaCLSID)), 0, 1,
		uintptr(unsafe.Pointer(&uiaClientIID)), uintptr(unsafe.Pointer(&client))) // CLSCTX_INPROC_SERVER
	if err := uiaHRESULT("CoCreateInstance", coStatus); err != nil {
		cleanup()
		return nil, root, nil, err
	}
	if client == nil {
		cleanup()
		return nil, root, nil, ErrUnavailable
	}
	if err := configureUIA(ctx, client); err != nil {
		cleanup()
		return nil, root, nil, err
	}
	if _, err := tree.window(ctx); err != nil {
		cleanup()
		return nil, root, nil, err
	}
	tree.client = client
	tree.cache = newUIACacheRequest(ctx, client)
	if tree.cache != nil {
		root.object, err = client.interfaceAt(ctx, uiaElementFromHandleBuildCache, hwnd, uintptr(unsafe.Pointer(tree.cache)))
		root.cached = err == nil && root.object != nil
	}
	if root.object == nil {
		root.object, err = client.interfaceAt(ctx, uiaElementFromHandle, hwnd)
	}
	if err == nil {
		tree.walker, err = client.interfaceAt(ctx, uiaRawViewWalker)
	}
	if err != nil || root.object == nil || tree.walker == nil {
		cleanup()
		if err == nil {
			err = ErrUnavailable
		}
		return nil, uiaNode{}, nil, err
	}
	root.tree = tree
	var rootHWND uintptr
	if err := root.object.out(ctx, uiaCurrentHWND, unsafe.Pointer(&rootHWND)); err != nil || rootHWND != hwnd {
		cleanup()
		if err == nil {
			err = ErrScopeDenied
		}
		return nil, uiaNode{}, nil, err
	}
	return tree, root, cleanup, nil
}

const uiaCallTimeoutMS = 200

func configureUIA(ctx context.Context, client *uiaObject) error {
	if err := client.call(ctx, uiaPutAutoSetFocus, 0); err != nil {
		return err
	}
	if err := client.call(ctx, uiaPutConnectionTimeout, uiaCallTimeoutMS); err != nil {
		return err
	}
	return client.call(ctx, uiaPutTransactionTimeout, uiaCallTimeoutMS)
}

func (t *uiaTree) window(ctx context.Context) (Window, error) {
	if t.authorize == nil || t.hwnd == 0 || t.expected.RootOwnerID == "" || t.expected.ProcessName == "" {
		return Window{}, ErrScopeDenied
	}
	if err := t.authorize(); err != nil {
		return Window{}, err
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return Window{}, err
	}
	defer end()
	actual, err := describeWindowsWindow(t.hwnd, false)
	if err != nil {
		return Window{}, err
	}
	current, err := workHandle(ctx)
	if err != nil {
		return Window{}, err
	}
	if current != t.hwnd || !SameSemanticWindow(t.expected, actual) {
		return Window{}, ErrScopeDenied
	}
	return actual, ctx.Err()
}

func (n uiaNode) firstChild(ctx context.Context) (semanticTreeNode, error) {
	var password int32
	if err := n.object.out(ctx, uiaCurrentPassword, unsafe.Pointer(&password)); err != nil {
		if errors.Is(err, ErrSemanticStale) {
			return nil, nil
		}
		return nil, err
	}
	if password != 0 {
		return nil, nil
	}
	return n.navigate(ctx, uiaFirstChild)
}

func (n uiaNode) nextSibling(ctx context.Context) (semanticTreeNode, error) {
	return n.navigate(ctx, uiaNextSibling)
}

func (n uiaNode) navigate(ctx context.Context, method int) (semanticTreeNode, error) {
	if n.tree.cache != nil {
		cached := uiaFirstChildBuildCache
		if method == uiaNextSibling {
			cached = uiaNextSiblingBuildCache
		}
		object, err := n.tree.walker.interfaceAt(ctx, cached, uintptr(unsafe.Pointer(n.object)), uintptr(unsafe.Pointer(n.tree.cache)))
		if err == nil {
			if object == nil {
				return nil, nil
			}
			return uiaNode{object: object, tree: n.tree, cached: true}, nil
		}
		object.release()
	}
	object, err := n.tree.walker.interfaceAt(ctx, method, uintptr(unsafe.Pointer(n.object)))
	if errors.Is(err, ErrSemanticStale) {
		object.release()
		return nil, nil
	}
	if err != nil || object == nil {
		return nil, err
	}
	return uiaNode{object: object, tree: n.tree}, nil
}

func (n uiaNode) release() {
	n.object.release()
}

func (n uiaNode) owned(ctx context.Context) (bool, error) {
	if err := n.tree.authorize(); err != nil {
		return false, err
	}
	var pid uint32
	if err := n.object.out(ctx, uiaCurrentProcessID, unsafe.Pointer(&pid)); err != nil {
		return false, err
	}
	if pid == 0 || int(pid) != n.tree.expected.PID {
		return false, nil
	}
	var hwnd uintptr
	if err := n.object.out(ctx, uiaCurrentHWND, unsafe.Pointer(&hwnd)); err != nil {
		return false, err
	}
	return n.ownedBy(pid, hwnd)
}

// ownedBy applies the ownership rule to a process id and native handle that
// were read from the element (live or from the cache).
func (n uiaNode) ownedBy(pid uint32, hwnd uintptr) (bool, error) {
	if err := n.tree.authorize(); err != nil {
		return false, err
	}
	if pid == 0 || int(pid) != n.tree.expected.PID {
		return false, nil
	}
	if hwnd == 0 {
		// Virtual elements must be reached through an unbroken chain of
		// PID-checked nodes starting at the verified native UIA root.
		return true, nil
	}
	root, _, _ := getAncestor.Call(hwnd, 2) // GA_ROOT, excludes owned top-level popups.
	var hwndPID uint32
	thread, _, _ := windowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&hwndPID)))
	return root == n.tree.hwnd && thread != 0 && hwndPID == pid, nil
}

func (n uiaNode) describe(ctx context.Context) (SemanticElement, bool, error) {
	if n.cached {
		element, visible, err := n.describeCached(ctx)
		if !errors.Is(err, errUIACacheMiss) {
			return element, visible, err
		}
	}
	return n.describeCurrent(ctx)
}

func (n uiaNode) describeCurrent(ctx context.Context) (SemanticElement, bool, error) {
	var element SemanticElement
	var rect winRect
	if err := n.object.out(ctx, uiaCurrentRectangle, unsafe.Pointer(&rect)); err != nil {
		return element, false, err
	}
	owner := n.tree.expected
	viewport := image.Rect(owner.X, owner.Y, owner.X+owner.Width, owner.Y+owner.Height)
	// Avoid normalizing inverted coordinates from an untrusted provider.
	if rect.left >= rect.right || rect.top >= rect.bottom || !rect.image().In(viewport) {
		return element, false, nil
	}
	var offscreen int32
	if err := n.object.out(ctx, uiaCurrentOffscreen, unsafe.Pointer(&offscreen)); err != nil || offscreen != 0 {
		return element, false, err
	}
	if allowed, err := n.owned(ctx); err != nil || !allowed {
		return element, false, err
	}
	if allowed, err := n.object.provenNonPassword(ctx); err != nil || !allowed {
		return element, false, err
	}
	owner, err := n.tree.window(ctx)
	if err != nil {
		return element, false, err
	}
	var controlType int32
	if err := n.object.out(ctx, uiaCurrentControlType, unsafe.Pointer(&controlType)); err != nil {
		return element, false, err
	}
	name, err := n.object.stringAt(ctx, uiaCurrentName, SemanticMaxLabelBytes)
	if err != nil {
		return element, false, ignoreUIALabelLimit(err)
	}
	id, err := n.object.stringAt(ctx, uiaCurrentAutomationID, SemanticMaxLabelBytes)
	if err != nil {
		return element, false, ignoreUIALabelLimit(err)
	}
	nativeID, err := n.object.runtimeID(ctx)
	if err != nil {
		return element, false, err
	}
	if allowed, err := n.owned(ctx); err != nil || !allowed {
		return element, false, err
	}
	element = SemanticElement{Owner: owner, NativeID: nativeID, Role: uiaRole(controlType),
		Name: name, AutomationID: id, Bounds: rect.image()}
	if uiaInvokeEnabled() {
		element.CanInvoke = n.object.invokeAvailable(ctx)
	}
	return element, true, nil
}

func ignoreUIALabelLimit(err error) error {
	if errors.Is(err, errUIAStringLimit) {
		return nil
	}
	return err
}

func (n uiaNode) value(ctx context.Context) (string, error) {
	if allowed, err := n.owned(ctx); err != nil {
		return "", err
	} else if !allowed {
		return "", ErrScopeDenied
	}
	if allowed, err := n.object.provenNonPassword(ctx); err != nil {
		return "", err
	} else if !allowed {
		return "", ErrScopeDenied
	}
	if _, err := n.tree.window(ctx); err != nil {
		return "", err
	}
	value, _, err := firstSemanticValue(n.valueSources(ctx))
	if err != nil {
		return "", err
	}
	if _, err := n.tree.window(ctx); err != nil {
		return "", err
	}
	if n.cached {
		// The caller re-describes the element after reading; with a cached
		// node that would only repeat the cache, so compare live here.
		before, _, err := n.describeCached(ctx)
		if err != nil && !errors.Is(err, errUIACacheMiss) {
			return "", err
		}
		after, visible, err := n.describeCurrent(ctx)
		if err != nil {
			return "", err
		}
		if !visible || (before.NativeID != "" && !after.SameTarget(before)) {
			return "", ErrScopeDenied
		}
	}
	return value, nil
}

func uiaRole(controlType int32) string {
	switch controlType {
	case 50000:
		return "button"
	case 50002:
		return "check_box"
	case 50003:
		return "combo_box"
	case 50004:
		return "edit"
	case 50005:
		return "link"
	case 50007:
		return "list_item"
	case 50008:
		return "list"
	case 50011:
		return "menu_item"
	case 50013:
		return "radio_button"
	case 50019:
		return "tab_item"
	case 50020:
		return "text"
	case 50028:
		return "data_grid"
	case 50029:
		return "data_item"
	case 50030:
		return "document"
	case 50032:
		return "window"
	case 50033:
		return "pane"
	case 50036:
		return "table"
	default:
		return "custom"
	}
}

var (
	uiaCLSID     = windows.GUID{Data1: 0xe22ad333, Data2: 0xb25f, Data3: 0x460c, Data4: [8]byte{0x83, 0xd0, 0x05, 0x81, 0x10, 0x73, 0x95, 0xc9}}
	uiaClientIID = windows.GUID{Data1: 0x34723aff, Data2: 0x0c9d, Data3: 0x49d0, Data4: [8]byte{0x98, 0x96, 0x7a, 0xb5, 0x2d, 0xf8, 0xcd, 0x8a}}
	uiaValueIID  = windows.GUID{Data1: 0xa94cd8b1, Data2: 0x0844, Data3: 0x4cd6, Data4: [8]byte{0x9d, 0x2d, 0x64, 0x05, 0x37, 0xab, 0x39, 0xe9}}
)
