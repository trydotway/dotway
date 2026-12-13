package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strconv"
	"strings"
	"unsafe"
)

const (
	axNumberDoubleType = 13
	axSecureTextField  = "AXSecureTextField"
)

var axReaderSlot = make(chan struct{}, 1)

type axSemanticTree struct {
	q         *quartzAPI
	owner     Window
	authorize func() error
	root      uintptr
}

type axSemanticNode struct {
	tree         *axSemanticTree
	object       uintptr
	parent       uintptr
	index, count int
}

var _ SemanticReader = quartzDesktop{}
var _ SemanticAvailabilityReporter = quartzDesktop{}

func (quartzDesktop) SemanticAvailable(ctx context.Context) bool {
	q, err := beginQuartz(ctx)
	return err == nil && q.axTrusted()
}

func (quartzDesktop) FindElements(ctx context.Context, owner Window, query SemanticQuery, authorize func() error) ([]SemanticElement, error) {
	if err := validateSemanticQuery(query); err != nil {
		return nil, err
	}
	return runSemanticRead(ctx, axReaderSlot, func(ctx context.Context) ([]SemanticElement, error) {
		tree, root, cleanup, err := openAXSemanticTree(ctx, owner, authorize)
		if err != nil {
			return nil, err
		}
		defer cleanup()
		elements, err := findSemanticTree(ctx, root, query)
		if err != nil {
			return nil, err
		}
		if err := tree.authorized(ctx); err != nil {
			return nil, err
		}
		return elements, nil
	})
}

func (quartzDesktop) ReadElement(ctx context.Context, owner Window, query SemanticQuery, expected SemanticElement, authorize func() error) (SemanticValue, error) {
	if err := validateSemanticQuery(query); err != nil {
		return SemanticValue{}, err
	}
	return runSemanticRead(ctx, axReaderSlot, func(ctx context.Context) (SemanticValue, error) {
		tree, root, cleanup, err := openAXSemanticTree(ctx, owner, authorize)
		if err != nil {
			return SemanticValue{}, err
		}
		defer cleanup()
		value, err := readSemanticTree(ctx, root, query, expected)
		if err != nil {
			return SemanticValue{}, err
		}
		if err := tree.authorized(ctx); err != nil {
			return SemanticValue{}, err
		}
		return value, nil
	})
}

func openAXSemanticTree(ctx context.Context, owner Window, authorize func() error) (*axSemanticTree, semanticTreeNode, func(), error) {
	if authorize == nil || owner.PID <= 0 || owner.WindowID == "" || owner.ScopeID == "" || !owner.Controllable || owner.Elevated {
		return nil, nil, func() {}, ErrScopeDenied
	}
	if err := authorize(); err != nil {
		return nil, nil, func() {}, err
	}
	current, err := (quartzDesktop{}).ActiveWindow(ctx)
	if err != nil || !SameSemanticWindow(owner, current) {
		return nil, nil, func() {}, ErrScopeDenied
	}
	q, err := beginQuartz(ctx)
	if err != nil {
		return nil, nil, func() {}, err
	}
	if !q.axTrusted() {
		return nil, nil, func() {}, fmt.Errorf("%w: macOS Accessibility permission is required", ErrUnavailable)
	}
	app := q.makeAXApp(int32(owner.PID))
	if app == 0 {
		return nil, nil, func() {}, fmt.Errorf("%w: scoped macOS application has no accessibility object", ErrUnavailable)
	}
	window := q.attribute(app, "AXFocusedWindow")
	q.release(app)
	if window == 0 {
		return nil, nil, func() {}, fmt.Errorf("%w: scoped macOS application has no focused accessibility window", ErrUnavailable)
	}
	title, _ := q.axString(window, "AXTitle", 4096)
	identifier, _ := q.axString(window, "AXIdentifier", SemanticMaxLabelBytes)
	if darwinAXWindowID(owner.PID, q.cfHash(window), title, identifier) != owner.WindowID {
		q.release(window)
		return nil, nil, func() {}, ErrScopeDenied
	}
	tree := &axSemanticTree{q: q, owner: owner, authorize: authorize, root: window}
	root := &axSemanticNode{tree: tree, object: window}
	cleanup := func() {
		if tree.root != 0 {
			q.release(tree.root)
			tree.root = 0
		}
	}
	if err := tree.authorized(ctx); err != nil {
		cleanup()
		return nil, nil, func() {}, err
	}
	return tree, root, cleanup, nil
}

func (t *axSemanticTree) authorized(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.authorize == nil {
		return ErrScopeDenied
	}
	if err := t.authorize(); err != nil {
		return err
	}
	current, err := (quartzDesktop{}).ActiveWindow(ctx)
	if err != nil || !SameSemanticWindow(t.owner, current) {
		return ErrScopeDenied
	}
	return nil
}

func (n *axSemanticNode) firstChild(ctx context.Context) (semanticTreeNode, error) {
	if ok, err := n.owned(ctx); err != nil || !ok {
		return nil, errors.Join(ErrScopeDenied, err)
	}
	count, err := n.tree.q.axChildrenCount(n.object)
	if err != nil || count <= 0 {
		return nil, err
	}
	if count > semanticMaxVisited {
		count = semanticMaxVisited + 1
	}
	child, err := n.tree.q.axChildAt(n.object, 0)
	if err != nil || child == 0 {
		return nil, err
	}
	return &axSemanticNode{
		tree: n.tree, object: child, parent: n.tree.q.retain(n.object),
		index: 0, count: count,
	}, nil
}

func (n *axSemanticNode) nextSibling(ctx context.Context) (semanticTreeNode, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	next := n.index + 1
	if n.parent == 0 || next >= n.count {
		return nil, nil
	}
	child, err := n.tree.q.axChildAt(n.parent, next)
	if err != nil || child == 0 {
		return nil, err
	}
	return &axSemanticNode{
		tree: n.tree, object: child, parent: n.tree.q.retain(n.parent),
		index: next, count: n.count,
	}, nil
}

func (n *axSemanticNode) release() {
	if n == nil || n.tree == nil || n.tree.q == nil {
		return
	}
	if n.object != 0 && n.object != n.tree.root {
		n.tree.q.release(n.object)
		n.object = 0
	}
	if n.parent != 0 {
		n.tree.q.release(n.parent)
		n.parent = 0
	}
}

func (n *axSemanticNode) owned(ctx context.Context) (bool, error) {
	if err := n.tree.authorized(ctx); err != nil {
		return false, err
	}
	if n.object == 0 {
		return false, nil
	}
	var pid int32
	if n.tree.q.axPID(n.object, &pid) != 0 {
		return false, ErrScopeDenied
	}
	return int(pid) == n.tree.owner.PID, nil
}

func (n *axSemanticNode) describe(ctx context.Context) (SemanticElement, bool, error) {
	empty := SemanticElement{Owner: n.tree.owner}
	if ok, err := n.owned(ctx); err != nil || !ok {
		return empty, false, err
	}
	q := n.tree.q
	roleRaw, _ := q.axString(n.object, "AXRole", SemanticMaxLabelBytes)
	subrole, _ := q.axString(n.object, "AXSubrole", SemanticMaxLabelBytes)
	if subrole == axSecureTextField || strings.Contains(strings.ToLower(subrole), "securetext") {
		return empty, false, nil
	}
	name, _ := q.axString(n.object, "AXTitle", SemanticMaxLabelBytes)
	if name == "" {
		name, _ = q.axString(n.object, "AXDescription", SemanticMaxLabelBytes)
	}
	identifier, _ := q.axString(n.object, "AXIdentifier", SemanticMaxLabelBytes)
	bounds, _ := q.axBounds(n.object)
	hash := q.cfHash(n.object)
	if hash == 0 {
		return empty, false, nil
	}
	element := SemanticElement{
		Owner:        n.tree.owner,
		NativeID:     windowIdentity("darwin-ax-element", n.tree.owner.ScopeID, strconv.Itoa(n.tree.owner.PID), strconv.FormatUint(uint64(hash), 16)),
		Role:         darwinAXRole(roleRaw),
		Name:         strings.ToValidUTF8(name, "�"),
		AutomationID: strings.ToValidUTF8(identifier, "�"),
		Bounds:       bounds,
		CanInvoke:    false,
	}
	ownerBounds := image.Rect(n.tree.owner.X, n.tree.owner.Y, n.tree.owner.X+n.tree.owner.Width, n.tree.owner.Y+n.tree.owner.Height)
	return element, !bounds.Empty() && bounds.Overlaps(ownerBounds), nil
}

func (n *axSemanticNode) value(ctx context.Context) (string, error) {
	if ok, err := n.owned(ctx); err != nil || !ok {
		return "", errors.Join(ErrScopeDenied, err)
	}
	subrole, _ := n.tree.q.axString(n.object, "AXSubrole", SemanticMaxLabelBytes)
	if subrole == axSecureTextField || strings.Contains(strings.ToLower(subrole), "securetext") {
		return "", ErrScopeDenied
	}
	for _, attr := range []string{"AXValue", "AXSelectedText", "AXTitle", "AXDescription"} {
		if value, ok, err := n.tree.q.axScalar(n.object, attr, SemanticMaxValueBytes); err != nil {
			return "", err
		} else if ok {
			return value, nil
		}
	}
	return "", nil
}

func (q *quartzAPI) axChildrenCount(object uintptr) (int, error) {
	key := q.cfString("AXChildren")
	if key == 0 {
		return 0, ErrUnavailable
	}
	defer q.release(key)
	var count int
	if code := q.axAttributeCount(object, key, &count); code != 0 {
		return 0, nil
	}
	if count < 0 {
		return 0, errors.New("invalid macOS accessibility child count")
	}
	return count, nil
}

func (q *quartzAPI) axChildAt(object uintptr, index int) (uintptr, error) {
	key := q.cfString("AXChildren")
	if key == 0 {
		return 0, ErrUnavailable
	}
	defer q.release(key)
	var values uintptr
	if code := q.axAttributeSlice(object, key, index, 1, &values); code != 0 || values == 0 {
		return 0, nil
	}
	defer q.release(values)
	if q.arrayCount(values) != 1 {
		return 0, nil
	}
	child := q.arrayValue(values, 0)
	if child == 0 {
		return 0, nil
	}
	return q.retain(child), nil
}

func (q *quartzAPI) axString(object uintptr, attr string, limit int) (string, error) {
	value := q.attribute(object, attr)
	if value == 0 {
		return "", nil
	}
	defer q.release(value)
	if q.cfTypeID(value) != q.stringTypeID() {
		return "", nil
	}
	return q.copyString(value, limit)
}

func (q *quartzAPI) axBounds(object uintptr) (image.Rectangle, error) {
	position := q.attribute(object, "AXPosition")
	size := q.attribute(object, "AXSize")
	if position != 0 {
		defer q.release(position)
	}
	if size != 0 {
		defer q.release(size)
	}
	var rect cgRect
	if position == 0 || size == 0 ||
		!q.getAXValue(position, 1, unsafe.Pointer(&rect.Origin)) ||
		!q.getAXValue(size, 2, unsafe.Pointer(&rect.Size)) {
		return image.Rectangle{}, nil
	}
	return rect.image(), nil
}

func (q *quartzAPI) axScalar(object uintptr, attr string, limit int) (string, bool, error) {
	value := q.attribute(object, attr)
	if value == 0 {
		return "", false, nil
	}
	defer q.release(value)
	switch q.cfTypeID(value) {
	case q.stringTypeID():
		text, err := q.copyString(value, limit)
		if err != nil {
			return "", false, err
		}
		if len(text) > limit {
			return "", false, errors.New("macOS accessibility value exceeds the text limit")
		}
		return strings.ToValidUTF8(text, "�"), true, nil
	case q.numberTypeID():
		var number float64
		if !q.numberValue(value, axNumberDoubleType, unsafe.Pointer(&number)) {
			return "", false, nil
		}
		return strconv.FormatFloat(number, 'g', -1, 64), true, nil
	default:
		return "", false, nil
	}
}

func darwinAXRole(role string) string {
	switch role {
	case "AXButton":
		return "button"
	case "AXCheckBox":
		return "check_box"
	case "AXComboBox":
		return "combo_box"
	case "AXRadioButton":
		return "radio_button"
	case "AXSlider":
		return "slider"
	case "AXTextField", "AXTextArea":
		return "edit"
	case "AXStaticText":
		return "text"
	case "AXList":
		return "list"
	case "AXRow", "AXCell":
		return "data_item"
	case "AXTable":
		return "table"
	case "AXOutline":
		return "tree"
	case "AXMenuItem":
		return "menu_item"
	case "AXProgressIndicator":
		return "progress_bar"
	case "AXWindow":
		return "window"
	case "AXSheet":
		return "dialog"
	case "AXGroup", "AXScrollArea":
		return "pane"
	default:
		return "custom"
	}
}
