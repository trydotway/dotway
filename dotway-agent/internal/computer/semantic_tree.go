package computer

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"
)

// semanticMaxVisited bounds one query; the walk is breadth-first so shallow
// controls (an Excel Name Box or formula bar) are reached before the deep
// ribbon and grid subtrees exhaust it.
const semanticMaxVisited = 512

var errSemanticTreeLimit = fmt.Errorf("%w: semantic tree visit limit reached", ErrUnavailable)

// Each child or sibling obtained from the provider owns one reference.
type semanticTreeNode interface {
	firstChild(context.Context) (semanticTreeNode, error)
	nextSibling(context.Context) (semanticTreeNode, error)
	release()
	owned(context.Context) (bool, error)
	describe(context.Context) (SemanticElement, bool, error)
	value(context.Context) (string, error)
}

func validateSemanticQuery(q SemanticQuery) error {
	if q.Limit < 1 || q.Limit > SemanticMaxResults || q.MaxDepth < 1 || q.MaxDepth > q.DepthLimit() ||
		(q.Role == "" && len(q.Roles) == 0 && q.Name == "" && q.AutomationID == "") {
		return errors.New("invalid semantic query bounds or selectors")
	}
	for _, selector := range []string{q.Role, q.Name, q.AutomationID} {
		if len(selector) > SemanticMaxLabelBytes || !utf8.ValidString(selector) {
			return errors.New("invalid semantic selector")
		}
	}
	return nil
}

func findSemanticTree(ctx context.Context, root semanticTreeNode, query SemanticQuery) ([]SemanticElement, error) {
	elements := []SemanticElement{}
	seen := make(map[string]bool)
	err := walkSemanticTree(ctx, root, query, func(_ semanticTreeNode, element SemanticElement) (bool, error) {
		if seen[element.NativeID] {
			return false, fmt.Errorf("%w: ambiguous semantic element identity", ErrUnavailable)
		}
		seen[element.NativeID] = true
		elements = append(elements, element)
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	return elements, nil
}

func readSemanticTree(ctx context.Context, root semanticTreeNode, query SemanticQuery, expected SemanticElement) (SemanticValue, error) {
	var result SemanticValue
	err := walkSemanticTree(ctx, root, query, func(node semanticTreeNode, current SemanticElement) (bool, error) {
		if current.NativeID != expected.NativeID {
			return false, nil
		}
		if !current.SameTarget(expected) {
			return false, ErrScopeDenied
		}
		value, err := node.value(ctx)
		if err != nil {
			return false, err
		}
		if len(value) > SemanticMaxValueBytes || !utf8.ValidString(value) {
			return false, errors.New("semantic value exceeds the text limit")
		}
		after, visible, err := node.describe(ctx)
		if err != nil {
			return false, err
		}
		if !visible || !after.SameTarget(current) {
			return false, ErrScopeDenied
		}
		result = SemanticValue{Element: after, Text: value}
		return true, nil
	})
	if err != nil {
		return SemanticValue{}, err
	}
	if result.Element.NativeID == "" {
		return SemanticValue{}, fmt.Errorf("%w: semantic element could not be resolved again", ErrUnavailable)
	}
	return result, nil
}

type semanticTreeWalk struct {
	query            SemanticQuery
	visited, matches int
	visit            func(semanticTreeNode, SemanticElement) (bool, error)
}

func walkSemanticTree(ctx context.Context, root semanticTreeNode, query SemanticQuery, visit func(semanticTreeNode, SemanticElement) (bool, error)) error {
	if err := validateSemanticQuery(query); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	allowed, err := root.owned(ctx)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrScopeDenied
	}
	walk := semanticTreeWalk{query: query, visit: visit}
	_, err = walk.children(ctx, root, 1)
	if err != nil {
		return err
	}
	return ctx.Err()
}

type queuedSemanticNode struct {
	node  semanticTreeNode
	depth int
}

// children walks the subtree under parent level by level. Siblings are
// fetched and examined one at a time (nothing past a match limit or the visit
// ceiling is requested); nodes to descend into wait in a queue holding their
// single reference, which is released exactly once, also on early exit.
func (w *semanticTreeWalk) children(ctx context.Context, parent semanticTreeNode, depth int) (bool, error) {
	var pending []queuedSemanticNode
	defer func() {
		for _, q := range pending {
			q.node.release()
		}
	}()
	level := func(of semanticTreeNode, at int) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		node, err := of.firstChild(ctx)
		if errors.Is(err, ErrSemanticStale) {
			return false, nil
		}
		for node != nil && err == nil {
			stop, descend, nodeErr := w.node(ctx, node, at)
			if nodeErr != nil || stop {
				node.release()
				if errors.Is(nodeErr, ErrSemanticStale) {
					return false, nil
				}
				return stop, nodeErr
			}
			var next semanticTreeNode
			next, err = node.nextSibling(ctx)
			if errors.Is(err, ErrSemanticStale) {
				err = nil
				next = nil
			}
			if descend {
				pending = append(pending, queuedSemanticNode{node, at})
			} else {
				node.release()
			}
			node = next
		}
		if node != nil {
			node.release()
		}
		return false, err
	}
	if stop, err := level(parent, depth); err != nil || stop {
		return stop, err
	}
	for len(pending) > 0 {
		current := pending[0]
		pending = pending[1:]
		stop, err := level(current.node, current.depth+1)
		current.node.release()
		if err != nil || stop {
			return stop, err
		}
	}
	return false, nil
}

// gridRoles hold one node per cell; they are entered only when the query
// targets cells or tables.
func semanticGridRole(role string) bool {
	return role == "data_grid" || role == "table"
}

func (w *semanticTreeWalk) node(ctx context.Context, node semanticTreeNode, depth int) (stop, descend bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, false, err
	}
	if w.visited == semanticMaxVisited {
		return false, false, errSemanticTreeLimit
	}
	w.visited++
	// A foreign node cannot lend its ancestry to descendants with missing HWNDs.
	allowed, err := node.owned(ctx)
	if err != nil || !allowed {
		return false, false, err
	}
	element, visible, err := node.describe(ctx)
	if err != nil {
		return false, false, err
	}
	if visible && element.NativeID != "" && w.query.Matches(element) {
		w.matches++
		stop, err := w.visit(node, element)
		if err != nil || stop || w.matches == w.query.Limit {
			return stop || w.matches == w.query.Limit, false, err
		}
	}
	if depth == w.query.MaxDepth {
		return false, false, nil
	}
	if semanticGridRole(element.Role) && !(w.query.Role == "data_item" || semanticGridRole(w.query.Role)) {
		return false, false, nil
	}
	return false, true, nil
}

// UIA calls are synchronous. Keep a single slot occupied until the worker has
// returned, even when the caller's deadline expires first.
func runSemanticRead[T any](ctx context.Context, slot chan struct{}, read func(context.Context) (T, error)) (T, error) {
	return runSemanticReadWithin(ctx, slot, SemanticTimeout, read)
}

func runSemanticReadWithin[T any](ctx context.Context, slot chan struct{}, timeout time.Duration, read func(context.Context) (T, error)) (T, error) {
	var empty T
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	select {
	case slot <- struct{}{}:
	default:
		return empty, fmt.Errorf("%w: semantic provider is still busy", ErrUnavailable)
	}
	type reply struct {
		value T
		err   error
	}
	done := make(chan reply, 1)
	go func() {
		var result reply
		result.value, result.err = read(ctx)
		<-slot
		done <- result
	}()
	select {
	case <-ctx.Done():
		return empty, ctx.Err()
	case result := <-done:
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		return result.value, result.err
	}
}
