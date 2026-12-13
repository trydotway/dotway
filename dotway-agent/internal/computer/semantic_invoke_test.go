package computer

import (
	"context"
	"errors"
	"image"
	"testing"
)

// T902 production invoke core is exercised here with synthetic fail-closed fixtures.
type invokeFixture struct {
	root, target, other *fixtureSemanticNode
	prepared, released  int
	dispatched          int
	invocable           bool
	dispatchErr         error
	authorized          []SemanticElement
	query               SemanticQuery
}

func newInvokeFixture() *invokeFixture {
	f := &invokeFixture{invocable: true, query: SemanticQuery{Role: "button", Limit: 8, MaxDepth: 4}}
	f.root = newFixtureSemanticNode("root")
	f.target = newFixtureSemanticNode("target")
	f.target.element.Role, f.target.element.Name = "button", "Apply"
	f.other = newFixtureSemanticNode("other")
	f.other.element.Role, f.other.element.Name = "button", "Cancel"
	f.other.element.Bounds = image.Rect(30, 4, 60, 20)
	f.root.child, f.target.sibling = f.target, f.other
	return f
}

func (f *invokeFixture) prepare(_ context.Context, node semanticTreeNode) (func(context.Context) error, func(), error) {
	f.prepared++
	release := func() { f.released++ }
	if !f.invocable {
		return nil, release, nil
	}
	return func(context.Context) error { f.dispatched++; return f.dispatchErr }, release, nil
}

func (f *invokeFixture) invoke(ctx context.Context, id string, authorize func(SemanticElement) error) error {
	if authorize == nil {
		authorize = func(e SemanticElement) error { f.authorized = append(f.authorized, e); return nil }
	}
	return invokeSemanticTree(ctx, f.root, f.query, id, f.prepare, authorize)
}

func TestSemanticInvokeDispatchesOnceAfterLiveAuthorization(t *testing.T) {
	f := newInvokeFixture()
	if err := f.invoke(t.Context(), "target", nil); err != nil {
		t.Fatal(err)
	}
	if f.dispatched != 1 || len(f.authorized) != 1 || !f.authorized[0].CanInvoke ||
		f.authorized[0].NativeID != "target" || f.prepared != f.released {
		t.Fatalf("dispatch=%d authorized=%+v prepared=%d released=%d", f.dispatched, f.authorized, f.prepared, f.released)
	}
}

func TestSemanticInvokeRefusesBeforeDispatch(t *testing.T) {
	for _, test := range []struct {
		name      string
		id        string
		change    func(*invokeFixture)
		authorize func(*invokeFixture) func(SemanticElement) error
		ctx       func(context.Context) context.Context
	}{
		{name: "unknown identity", id: "missing"},
		{name: "empty identity", id: ""},
		{name: "ambiguous identity", id: "target", change: func(f *invokeFixture) { f.other.element.NativeID = "target" }},
		{name: "protected target", id: "target", change: func(f *invokeFixture) { f.target.protected = true }},
		{name: "foreign target", id: "target", change: func(f *invokeFixture) { f.target.foreign = true }},
		{name: "not invocable", id: "target", change: func(f *invokeFixture) { f.invocable = false }},
		{name: "authorization refused", id: "target", authorize: func(*invokeFixture) func(SemanticElement) error {
			return func(SemanticElement) error { return ErrScopeDenied }
		}},
		{name: "moved during authorization", id: "target", authorize: func(f *invokeFixture) func(SemanticElement) error {
			return func(SemanticElement) error {
				f.target.element.Bounds = f.target.element.Bounds.Add(image.Pt(3, 0))
				return nil
			}
		}},
		{name: "renamed during authorization", id: "target", authorize: func(f *invokeFixture) func(SemanticElement) error {
			return func(SemanticElement) error { f.target.element.Name = "Delete"; return nil }
		}},
		{name: "window changed during authorization", id: "target", authorize: func(f *invokeFixture) func(SemanticElement) error {
			return func(SemanticElement) error { f.target.element.Owner.WindowID = "other-window"; return nil }
		}},
		{name: "became foreign during authorization", id: "target", authorize: func(f *invokeFixture) func(SemanticElement) error {
			return func(SemanticElement) error { f.target.foreign = true; return nil }
		}},
		{name: "became protected during authorization", id: "target", authorize: func(f *invokeFixture) func(SemanticElement) error {
			return func(SemanticElement) error { f.target.protected = true; return nil }
		}},
		{name: "canceled", id: "target", ctx: func(ctx context.Context) context.Context {
			ctx, cancel := context.WithCancel(ctx)
			cancel()
			return ctx
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newInvokeFixture()
			if test.change != nil {
				test.change(f)
			}
			var authorize func(SemanticElement) error
			if test.authorize != nil {
				authorize = test.authorize(f)
			}
			ctx := t.Context()
			if test.ctx != nil {
				ctx = test.ctx(ctx)
			}
			err := f.invoke(ctx, test.id, authorize)
			if err == nil || !errors.Is(err, ErrInputNotSent) || f.dispatched != 0 || f.prepared != f.released {
				t.Fatalf("err=%v dispatched=%d prepared=%d released=%d", err, f.dispatched, f.prepared, f.released)
			}
		})
	}
}

func TestSemanticInvokeProviderErrorIsUncertain(t *testing.T) {
	f := newInvokeFixture()
	f.dispatchErr = errors.New("provider returned an error after the call")
	err := f.invoke(t.Context(), "target", nil)
	if err == nil || errors.Is(err, ErrInputNotSent) || f.dispatched != 1 {
		t.Fatalf("post-dispatch error must stay uncertain and single: %v / %d", err, f.dispatched)
	}
}

type liveDescribeNode struct {
	*fixtureSemanticNode
	live SemanticElement
}

func (n liveDescribeNode) describeLive(context.Context) (SemanticElement, bool, error) {
	return n.live, true, nil
}

func TestSemanticInvokeComparesLiveNotCachedDescription(t *testing.T) {
	f := newInvokeFixture()
	live := f.target.element
	live.Name = "changed behind the cache"
	node := liveDescribeNode{fixtureSemanticNode: f.target, live: live}
	root := &liveRoot{fixtureSemanticNode: f.root, swap: map[*fixtureSemanticNode]semanticTreeNode{f.target: node}}
	err := invokeSemanticTree(t.Context(), root, f.query, "target", f.prepare, func(SemanticElement) error { return nil })
	if err == nil || !errors.Is(err, ErrInputNotSent) || f.dispatched != 0 {
		t.Fatalf("stale cached description allowed dispatch: %v / %d", err, f.dispatched)
	}
	node.live = f.target.element
	root.swap[f.target] = node
	if err := invokeSemanticTree(t.Context(), root, f.query, "target", f.prepare, func(SemanticElement) error { return nil }); err != nil || f.dispatched != 1 {
		t.Fatalf("matching live description did not dispatch: %v / %d", err, f.dispatched)
	}
}

// liveRoot issues wrapped children so the walker sees nodes with describeLive.
type liveRoot struct {
	*fixtureSemanticNode
	swap map[*fixtureSemanticNode]semanticTreeNode
}

func (r *liveRoot) firstChild(ctx context.Context) (semanticTreeNode, error) {
	child, err := r.fixtureSemanticNode.firstChild(ctx)
	if n, ok := child.(*fixtureSemanticNode); ok {
		if wrapped, ok := r.swap[n]; ok {
			return wrapped, err
		}
	}
	return child, err
}
