package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"testing"
	"time"
)

type fixtureSemanticNode struct {
	child, sibling                               *fixtureSemanticNode
	element                                      SemanticElement
	text                                         string
	foreign, protected                           bool
	afterRead                                    func()
	issued, released, inspected, described, read int
}

func (n *fixtureSemanticNode) firstChild(context.Context) (semanticTreeNode, error) {
	return issueSemanticNode(n.child), nil
}

func (n *fixtureSemanticNode) nextSibling(context.Context) (semanticTreeNode, error) {
	return issueSemanticNode(n.sibling), nil
}

func issueSemanticNode(n *fixtureSemanticNode) semanticTreeNode {
	if n == nil {
		return nil
	}
	n.issued++
	return n
}

func (n *fixtureSemanticNode) release() { n.released++ }

func (n *fixtureSemanticNode) owned(context.Context) (bool, error) {
	n.inspected++
	return !n.foreign, nil
}

func (n *fixtureSemanticNode) describe(context.Context) (SemanticElement, bool, error) {
	n.described++
	return n.element, !n.protected, nil
}

func (n *fixtureSemanticNode) value(context.Context) (string, error) {
	n.read++
	if n.afterRead != nil {
		n.afterRead()
	}
	return n.text, nil
}

func newFixtureSemanticNode(id string) *fixtureSemanticNode {
	owner := Window{Bounds: Bounds{Width: 200, Height: 100}, WindowID: "app-window", ScopeID: "approved-app",
		RootOwnerID: "app-window", PID: 17, ProcessName: "fixture.exe", Controllable: true}
	node := SemanticElement{Owner: owner, NativeID: id, Role: "edit", Name: "Name Box",
		AutomationID: "fixture-name-box", Bounds: image.Rect(4, 4, 25, 20)}
	return &fixtureSemanticNode{element: node, text: "A1"}
}

func TestDesktopSemanticTreePrunesForeignBranchesAndBoundsDepthAndResults(t *testing.T) {
	root := newFixtureSemanticNode("root")
	foreign := newFixtureSemanticNode("foreign")
	foreign.foreign = true
	foreign.child = newFixtureSemanticNode("cannot-inherit-foreign-ancestry")
	protected := newFixtureSemanticNode("protected")
	protected.protected = true
	first := newFixtureSemanticNode("first")
	first.child = newFixtureSemanticNode("too-deep")
	second := newFixtureSemanticNode("past-match-limit")
	root.child, foreign.sibling, protected.sibling, first.sibling = foreign, protected, first, second
	query := SemanticQuery{Role: "edit", Name: "Name Box", Limit: 1, MaxDepth: 1}

	got, err := findSemanticTree(t.Context(), root, query)
	if err != nil || len(got) != 1 || got[0].NativeID != first.element.NativeID {
		t.Fatalf("semantic query returned %v / %v", got, err)
	}
	if foreign.described != 0 || foreign.child.issued != 0 || first.child.issued != 0 || second.issued != 0 {
		t.Fatalf("foreign, deeper or post-limit elements were examined")
	}
	for _, node := range []*fixtureSemanticNode{foreign, protected, first} {
		if node.issued != 1 || node.released != 1 {
			t.Fatalf("unbalanced references for %s: %d / %d", node.element.NativeID, node.issued, node.released)
		}
	}
	query.Limit = 0
	if _, err := findSemanticTree(t.Context(), root, query); err == nil {
		t.Fatal("invalid result limit was accepted")
	}
}

func TestDesktopSemanticTreeVisitCeiling(t *testing.T) {
	root := newFixtureSemanticNode("root")
	parent := &root.child
	leaves := make([]*fixtureSemanticNode, semanticMaxVisited+12)
	for index := range leaves {
		node := newFixtureSemanticNode(fmt.Sprintf("wide-%d", index))
		leaves[index], *parent = node, node
		parent = &node.sibling
	}
	query := SemanticQuery{AutomationID: "absent", Limit: 1, MaxDepth: 16}
	_, err := findSemanticTree(t.Context(), root, query)
	if !errors.Is(err, errSemanticTreeLimit) {
		t.Fatalf("got %v, want visit ceiling", err)
	}
	visited := 0
	for _, node := range leaves {
		visited += node.inspected
		if node.issued != node.released {
			t.Fatalf("node leaked under visit pressure: %s", node.element.NativeID)
		}
	}
	if visited != semanticMaxVisited {
		t.Fatalf("visited %d elements, want %d", visited, semanticMaxVisited)
	}
}

func TestDesktopSemanticTreeReadRevalidatesElement(t *testing.T) {
	root, target := newFixtureSemanticNode("root"), newFixtureSemanticNode("target")
	root.child = target
	query := SemanticQuery{AutomationID: target.element.AutomationID, Limit: 1, MaxDepth: 1}
	expected := target.element
	got, err := readSemanticTree(t.Context(), root, query, expected)
	if err != nil || got.Text != "A1" || target.read != 1 {
		t.Fatalf("read valid fixture: %+v / %v / %d reads", got, err, target.read)
	}
	target.element.Bounds = target.element.Bounds.Add(image.Pt(1, 1))
	if got, err := readSemanticTree(t.Context(), root, query, expected); !errors.Is(err, ErrScopeDenied) ||
		got.Text != "" || target.read != 1 {
		t.Fatalf("read reused identifier: %+v / %v / %d reads", got, err, target.read)
	}
	target.element = expected
	target.afterRead = func() { target.protected = true }
	if got, err := readSemanticTree(t.Context(), root, query, expected); !errors.Is(err, ErrScopeDenied) || got.Text != "" {
		t.Fatalf("returned value after visibility changed: %+v / %v", got, err)
	}
	target.protected, target.afterRead = false, nil
	target.text = strings.Repeat("x", SemanticMaxValueBytes+1)
	if got, err := readSemanticTree(t.Context(), root, query, expected); err == nil || got.Text != "" {
		t.Fatalf("returned over-limit value: %+v / %v", got, err)
	}
}

func TestDesktopSemanticReadDeadlineKeepsSingleWorker(t *testing.T) {
	slot := make(chan struct{}, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	ended := make(chan error, 1)
	go func() {
		result, err := runSemanticRead(ctx, slot, func(ctx context.Context) (string, error) {
			close(started)
			<-release
			return "discarded value", nil
		})
		if result != "" {
			ended <- errors.New("request returned a result after deadline")
			return
		}
		ended <- err
	}()
	select {
	case <-started:
	case err := <-ended:
		t.Fatalf("worker did not start: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start")
	}
	select {
	case err := <-ended:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v, want deadline exceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("request did not return while the provider was blocked")
	}
	if _, err := runSemanticRead(t.Context(), slot, func(context.Context) (string, error) {
		return "new worker should not start", nil
	}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("second provider should be refused while busy: %v", err)
	}
}

// Excel replay: a deep ribbon subtree comes before the formula bar; a
// depth-first walk spent the whole visit budget in the ribbon.
func TestDesktopSemanticTreeReachesShallowControlBehindDeepSubtree(t *testing.T) {
	root := newFixtureSemanticNode("root")
	ribbon := newFixtureSemanticNode("ribbon")
	ribbon.element.Role, ribbon.element.Name = "pane", "Ribbon"
	deep := ribbon
	for i := 0; i < semanticMaxVisited+20; i++ {
		next := newFixtureSemanticNode(fmt.Sprintf("ribbon-%d", i))
		next.element.Role, next.element.Name = "button", fmt.Sprintf("Command %d", i)
		deep.child, deep = next, next
	}
	nameBox := newFixtureSemanticNode("name-box")
	root.child, ribbon.sibling = ribbon, nameBox
	got, err := findSemanticTree(t.Context(), root, SemanticQuery{Name: "Name Box", Limit: 1, MaxDepth: 16})
	if err != nil || len(got) != 1 || got[0].NativeID != "name-box" {
		t.Fatalf("shallow control not found before the visit ceiling: %v / %v", got, err)
	}
}

func TestDesktopSemanticTreeEntersGridsOnlyForCellQueries(t *testing.T) {
	build := func() (*fixtureSemanticNode, *fixtureSemanticNode) {
		root := newFixtureSemanticNode("root")
		grid := newFixtureSemanticNode("grid")
		grid.element.Role, grid.element.Name = "data_grid", "Grid"
		cell := newFixtureSemanticNode("cell-a1")
		cell.element.Role, cell.element.Name = "data_item", "A1"
		root.child, grid.child = grid, cell
		return root, cell
	}
	root, cell := build()
	if got, err := findSemanticTree(t.Context(), root, SemanticQuery{Name: "A1", Limit: 1, MaxDepth: 4}); err != nil || len(got) != 0 || cell.issued != 0 {
		t.Fatalf("a non-cell query entered the grid: %v / %v issued=%d", got, err, cell.issued)
	}
	root, cell = build()
	if got, err := findSemanticTree(t.Context(), root, SemanticQuery{Role: "data_item", Name: "A1", Limit: 1, MaxDepth: 4}); err != nil || len(got) != 1 || cell.issued != cell.released {
		t.Fatalf("a cell query did not reach the cell: %v / %v", got, err)
	}
}

type staleSemanticFixtureNode struct {
	child, sibling                                      semanticTreeNode
	staleChild, staleSibling, staleOwned, staleDescribe bool
	released                                            int
}

func (n *staleSemanticFixtureNode) firstChild(context.Context) (semanticTreeNode, error) {
	if n.staleChild {
		return nil, ErrSemanticStale
	}
	return n.child, nil
}
func (n *staleSemanticFixtureNode) nextSibling(context.Context) (semanticTreeNode, error) {
	if n.staleSibling {
		return nil, ErrSemanticStale
	}
	return n.sibling, nil
}
func (n *staleSemanticFixtureNode) owned(context.Context) (bool, error) {
	if n.staleOwned {
		return false, ErrSemanticStale
	}
	return true, nil
}
func (n *staleSemanticFixtureNode) describe(context.Context) (SemanticElement, bool, error) {
	if n.staleDescribe {
		return SemanticElement{}, false, ErrSemanticStale
	}
	return SemanticElement{
		NativeID: "live-node",
		Role:     "button",
		Name:     "safe",
		Bounds:   image.Rect(1, 1, 4, 4),
	}, true, nil
}
func (n *staleSemanticFixtureNode) value(context.Context) (string, error) { return "", nil }
func (n *staleSemanticFixtureNode) release()                              { n.released++ }

func TestDesktopSemanticTreePrunesStaleNativeBranches(t *testing.T) {
	query := SemanticQuery{Role: "button", Limit: 4, MaxDepth: 4}
	tests := map[string]semanticTreeNode{
		"stale child branch": &staleSemanticFixtureNode{
			child: &staleSemanticFixtureNode{staleChild: true},
		},
		"stale owned node": &staleSemanticFixtureNode{
			child: &staleSemanticFixtureNode{staleOwned: true},
		},
		"stale describe node": &staleSemanticFixtureNode{
			child: &staleSemanticFixtureNode{staleDescribe: true},
		},
		"stale sibling link": &staleSemanticFixtureNode{
			child: &staleSemanticFixtureNode{staleSibling: true},
		},
	}
	for name, root := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := findSemanticTree(t.Context(), root, query); err != nil {
				t.Fatalf("stale native branch failed the whole bounded read: %v", err)
			}
		})
	}
}

func TestDesktopSemanticTreeRootStaleStillFailsClosed(t *testing.T) {
	root := &staleSemanticFixtureNode{staleOwned: true}
	_, err := findSemanticTree(t.Context(), root, SemanticQuery{Role: "button", Limit: 1, MaxDepth: 2})
	if !errors.Is(err, ErrSemanticStale) {
		t.Fatalf("root stale must be reacquired by the platform reader, got %v", err)
	}
}
