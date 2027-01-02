package computer

import (
	"context"
	"errors"
	"testing"
)

type exactFixtureAncestor struct {
	up                 *exactFixtureAncestor
	foreign, protected bool
	issued, released   int
}

func (n *exactFixtureAncestor) owned(context.Context) (bool, error) { return !n.foreign, nil }
func (n *exactFixtureAncestor) nonPasswordAncestor(context.Context) (bool, error) {
	return !n.protected, nil
}
func (n *exactFixtureAncestor) isRoot(_ context.Context, root semanticExactAncestor) (bool, error) {
	return n == root, nil
}
func (n *exactFixtureAncestor) parent(context.Context) (semanticExactAncestor, error) {
	if n.up == nil {
		return nil, nil
	}
	n.up.issued++
	return n.up, nil
}
func (n *exactFixtureAncestor) release() { n.released++ }

func TestExactEditAncestryIsDepthAndBudgetBounded(t *testing.T) {
	root := &exactFixtureAncestor{}
	nodes := []*exactFixtureAncestor{root}
	for range 30 {
		nodes = append(nodes, &exactFixtureAncestor{up: nodes[len(nodes)-1]})
	}
	target := nodes[len(nodes)-1]
	prove := func(depth, budget int) (bool, error) {
		return proveSemanticExactPath(t.Context(), root, target, depth, &budget)
	}
	if ok, err := prove(SemanticMaxDepth, semanticMaxVisited); ok || err != nil {
		t.Fatalf("deep path escaped generic depth: %v %v", ok, err)
	}
	if ok, err := prove(SemanticNamedEditMaxDepth, semanticMaxVisited); !ok || err != nil {
		t.Fatalf("deep exact edit not proven: %v %v", ok, err)
	}
	if ok, err := prove(SemanticNamedEditMaxDepth, 9); ok || !errors.Is(err, errSemanticTreeLimit) {
		t.Fatalf("budget escaped: %v %v", ok, err)
	}

	for _, forbidden := range []*exactFixtureAncestor{root, nodes[12], target} {
		forbidden.foreign = true
		if ok, err := prove(SemanticNamedEditMaxDepth, semanticMaxVisited); ok || err != nil {
			t.Fatalf("foreign ancestry accepted")
		}
		forbidden.foreign = false
		forbidden.protected = true
		if ok, err := prove(SemanticNamedEditMaxDepth, semanticMaxVisited); ok || err != nil {
			t.Fatalf("password ancestry accepted")
		}
		forbidden.protected = false
	}
	disconnected := &exactFixtureAncestor{}
	if ok, err := proveSemanticExactPath(t.Context(), disconnected, target, SemanticNamedEditMaxDepth, newBudget()); ok || err != nil {
		t.Fatalf("unconnected root accepted")
	}
	for _, node := range nodes {
		if node.issued != node.released {
			t.Fatalf("ancestor reference leaked: %d/%d", node.issued, node.released)
		}
	}
}

func newBudget() *int { n := semanticMaxVisited; return &n }

func TestExactEditQueryDepthOnlyForNarrowSelector(t *testing.T) {
	for _, q := range []SemanticQuery{
		{Role: "edit", Limit: 2, MaxDepth: 64},
		{Name: "Server URL", Limit: 2, MaxDepth: 64},
		{Role: "button", Name: "Add", Limit: 2, MaxDepth: 64},
		{AutomationID: "RootWebArea", Limit: 1, MaxDepth: 64},
		{Role: "edit", Roles: []string{"button"}, Name: "Server URL", Limit: 2, MaxDepth: 64},
		{Role: "edit", Name: "Server URL", Limit: 2, MaxDepth: 65},
	} {
		if err := validateSemanticQuery(q); err == nil {
			t.Fatalf("unsafe query allowed: %+v", q)
		}
	}
	for _, q := range []SemanticQuery{
		{Role: "edit", Name: "Server URL", Limit: 2, MaxDepth: 64},
		{Role: "edit", AutomationID: "fixture-server-url", Limit: 2, MaxDepth: 64},
		{Role: "edit", Limit: 2, MaxDepth: 16},
	} {
		if err := validateSemanticQuery(q); err != nil {
			t.Fatalf("valid query rejected: %+v %v", q, err)
		}
	}
}

func TestExactEditResultsFailClosedWhenTruncatedOrDuplicate(t *testing.T) {
	one := SemanticElement{NativeID: "one"}
	two := SemanticElement{NativeID: "two"}
	if err := validateExactEditResults([]SemanticElement{one, two}, 1); !errors.Is(err, errSemanticAmbiguous) {
		t.Fatalf("picked first ambiguous match: %v", err)
	}
	if err := validateExactEditResults([]SemanticElement{one, two}, 2); err != nil {
		t.Fatalf("could not expose both matches: %v", err)
	}
	if err := validateExactEditResults([]SemanticElement{one, one}, 2); !errors.Is(err, errSemanticAmbiguous) {
		t.Fatalf("duplicate identity accepted: %v", err)
	}
	if err := validateExactEditResults([]SemanticElement{one}, 2); err != nil {
		t.Fatalf("single unique edit rejected: %v", err)
	}
}
