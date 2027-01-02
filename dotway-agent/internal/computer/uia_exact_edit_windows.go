package computer

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

const uiaCompareElements = 3 // IUIAutomation::CompareElements

// Limit the optimization to browser exact edit selectors; role-only discovery
// and every other app keep the existing raw view walk and result semantics.
func useUIAExactEdit(owner Window, q SemanticQuery) bool {
	if !q.NarrowExactEdit() {
		return false
	}
	switch strings.ToLower(owner.ProcessName) {
	case "msedge.exe", "chrome.exe", "brave.exe", "firefox.exe":
		return true
	default:
		return false
	}
}

func (n uiaNode) nonPasswordAncestor(ctx context.Context) (bool, error) {
	// The ordinary raw tree walk also checks CurrentIsPassword before
	// descending. The leaf must additionally prove its non-password state
	// using describeCurrent/value; no password value is ever requested.
	var password int32
	err := n.object.out(ctx, uiaCurrentPassword, unsafe.Pointer(&password))
	return err == nil && password == 0, err
}

func (n uiaNode) isRoot(ctx context.Context, root semanticExactAncestor) (bool, error) {
	r, ok := root.(uiaNode)
	if !ok || r.tree != n.tree || r.object == nil || n.tree.client == nil {
		return false, ErrScopeDenied
	}
	var same int32
	err := n.tree.client.out(ctx, uiaCompareElements, unsafe.Pointer(&same),
		uintptr(unsafe.Pointer(n.object)), uintptr(unsafe.Pointer(r.object)))
	return err == nil && same != 0, err
}

func (n uiaNode) parent(ctx context.Context) (semanticExactAncestor, error) {
	o, err := n.tree.walker.interfaceAt(ctx, uiaParentElement, uintptr(unsafe.Pointer(n.object)))
	if err != nil || o == nil {
		return nil, err
	}
	return uiaNode{object: o, tree: n.tree}, nil
}

type uiaExactEdit struct {
	node    uiaNode
	element SemanticElement
}

func releaseUIAExactEdits(edits []uiaExactEdit) {
	for _, edit := range edits {
		edit.node.release()
	}
}

// exactUIAEdits asks UI Automation to filter the authorized root's descendants
// by EXACT Name (or AutomationId). It only avoids unrelated tree traversal;
// every candidate still has its full raw ancestry and live properties checked.
// Neither this search nor its cache asks for the control's textual value.
func exactUIAEdits(ctx context.Context, root uiaNode, q SemanticQuery, remaining *int) ([]uiaExactEdit, error) {
	if _, err := root.tree.window(ctx); err != nil {
		return nil, err
	}
	client, cache := root.tree.client, root.tree.cache
	if client == nil || cache == nil {
		return nil, ErrUnavailable
	}
	property, selector := uintptr(uiaPropName), q.Name
	if selector == "" {
		property, selector = uiaPropAutomationID, q.AutomationID
	}
	wide := utf16.Encode([]rune(selector))
	if len(wide) == 0 {
		return nil, ErrUnavailable
	}
	label, _, _ := uiaSysAllocString.Call(uintptr(unsafe.Pointer(&wide[0])), uintptr(len(wide)))
	if label == 0 {
		return nil, ErrUnavailable
	}
	defer uiaSysFreeString.Call(label)
	value := uiaVariant{kind: uiaVarBSTR, data: [2]uintptr{label}}
	condition, err := client.interfaceAt(ctx, uiaCreatePropertyConditionEx, property, uintptr(unsafe.Pointer(&value)), 0)
	if err != nil || condition == nil {
		return nil, errors.Join(ErrUnavailable, err)
	}
	defer condition.release()

	// The single provider-side search can involve a large browser tree.
	// Give it only the remaining bounded request time; restore the short
	// ordinary UIA timeout before individual live/ancestry property reads.
	timeout := q.Timeout()
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline))
	}
	if timeout < time.Millisecond {
		return nil, errors.Join(ErrUnavailable, ctx.Err())
	}
	if err := client.call(ctx, uiaPutTransactionTimeout, uintptr(timeout.Milliseconds())); err != nil {
		return nil, err
	}
	list, err := root.object.interfaceAt(ctx, uiaFindAllBuildCache, uiaDescendants, uintptr(unsafe.Pointer(condition)), uintptr(unsafe.Pointer(cache)))
	restoreErr := client.call(ctx, uiaPutTransactionTimeout, uiaCallTimeoutMS)
	if err != nil || restoreErr != nil || list == nil {
		list.release()
		return nil, errors.Join(ErrUnavailable, err, restoreErr)
	}
	defer list.release()
	var count int32
	if err := list.out(ctx, uiaArrayLength, unsafe.Pointer(&count)); err != nil {
		return nil, err
	}
	// Never accept a partial native result set. Bound provider candidates
	// and all ancestor checks even if the selector matches too many nodes.
	if count < 0 || count > SemanticMaxResults {
		return nil, errSemanticTreeLimit
	}
	var edits []uiaExactEdit
	fail := func(err error) ([]uiaExactEdit, error) {
		releaseUIAExactEdits(edits)
		return nil, err
	}
	for i := range int(count) {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		item, err := list.interfaceAt(ctx, uiaArrayElement, uintptr(i))
		if err != nil || item == nil {
			return fail(errors.Join(ErrSemanticStale, err))
		}
		node := uiaNode{object: item, tree: root.tree}
		within, err := proveSemanticExactPath(ctx, root, node, q.MaxDepth, remaining)
		if err != nil || !within {
			node.release()
			if err != nil {
				return fail(err)
			}
			continue
		}
		element, visible, err := node.describeCurrent(ctx)
		if err != nil || !visible || !q.Matches(element) {
			node.release()
			if err != nil {
				return fail(err)
			}
			continue
		}
		edits = append(edits, uiaExactEdit{node: node, element: element})
	}
	elements := make([]SemanticElement, len(edits))
	for i, edit := range edits {
		elements[i] = edit.element
	}
	if err := validateExactEditResults(elements, q.Limit); err != nil {
		return fail(err)
	}
	if _, err := root.tree.window(ctx); err != nil {
		return fail(err)
	}
	return edits, nil
}

func findExactUIAEdits(ctx context.Context, root uiaNode, q SemanticQuery) ([]SemanticElement, error) {
	remaining := semanticMaxVisited
	edits, err := exactUIAEdits(ctx, root, q, &remaining)
	if err != nil {
		return nil, err
	}
	defer releaseUIAExactEdits(edits)
	elements := make([]SemanticElement, len(edits))
	for i, edit := range edits {
		elements[i] = edit.element
	}
	return elements, nil
}

func readExactUIAEdit(ctx context.Context, root uiaNode, q SemanticQuery, expected SemanticElement) (SemanticValue, error) {
	remaining := semanticMaxVisited
	edits, err := exactUIAEdits(ctx, root, q, &remaining)
	if err != nil {
		return SemanticValue{}, err
	}
	defer releaseUIAExactEdits(edits)
	// A named readback is never guessed from the first of several matches,
	// even when the caller requested an element reference from a larger list.
	if len(edits) != 1 {
		if len(edits) > 1 {
			return SemanticValue{}, errSemanticAmbiguous
		}
		return SemanticValue{}, ErrUnavailable
	}
	edit := edits[0]
	if !edit.element.SameTarget(expected) {
		return SemanticValue{}, ErrScopeDenied
	}
	value, err := edit.node.value(ctx)
	if err != nil {
		return SemanticValue{}, err
	}
	within, err := proveSemanticExactPath(ctx, root, edit.node, q.MaxDepth, &remaining)
	if err != nil || !within {
		return SemanticValue{}, errors.Join(ErrScopeDenied, err)
	}
	after, visible, err := edit.node.describeCurrent(ctx)
	if err != nil || !visible || !after.SameTarget(expected) {
		return SemanticValue{}, errors.Join(ErrScopeDenied, err)
	}
	if len(value) > SemanticMaxValueBytes || !utf8.ValidString(value) {
		return SemanticValue{}, ErrUnavailable
	}
	return SemanticValue{Element: after, Text: value}, nil
}
