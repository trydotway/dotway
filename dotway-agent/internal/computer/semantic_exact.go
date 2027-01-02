package computer

import (
	"context"
	"fmt"
)

// A provider-side exact search can skip a wide raw accessibility tree, but a
// returned node is only a candidate. Reconstruct its whole ancestry using the
// same ownership rule as the ordinary walk, all the way to the verified root.
// Every fetched parent owns one reference. The shared budget bounds ALL
// candidate paths, not just each path individually.
type semanticExactAncestor interface {
	owned(context.Context) (bool, error)
	nonPasswordAncestor(context.Context) (bool, error)
	isRoot(context.Context, semanticExactAncestor) (bool, error)
	parent(context.Context) (semanticExactAncestor, error)
	release()
}

func proveSemanticExactPath(ctx context.Context, root, target semanticExactAncestor, maxDepth int, remaining *int) (bool, error) {
	at, acquired := target, false
	defer func() {
		if acquired {
			at.release()
		}
	}()
	for depth := 0; depth <= maxDepth; depth++ {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if *remaining <= 0 {
			return false, errSemanticTreeLimit
		}
		*remaining--
		allowed, err := at.owned(ctx)
		if err != nil || !allowed {
			return false, err
		}
		allowed, err = at.nonPasswordAncestor(ctx)
		if err != nil || !allowed {
			return false, err
		}
		same, err := at.isRoot(ctx, root)
		if err != nil {
			return false, err
		}
		if same {
			return depth > 0, nil
		}
		if depth == maxDepth {
			return false, nil
		}
		parent, err := at.parent(ctx)
		if err != nil || parent == nil {
			if parent != nil {
				parent.release()
			}
			return false, err
		}
		if acquired {
			at.release()
		}
		at, acquired = parent, true
	}
	return false, nil
}

var errSemanticAmbiguous = fmt.Errorf("%w: exact edit selector is ambiguous", ErrUnavailable)

// Never issue a single reference from multiple exact matches. Callers asking
// for two can observe the ambiguity, but readback always requires one match.
func validateExactEditResults(elements []SemanticElement, limit int) error {
	seen := make(map[string]bool, len(elements))
	for _, e := range elements {
		if e.NativeID == "" || seen[e.NativeID] {
			return errSemanticAmbiguous
		}
		seen[e.NativeID] = true
	}
	if len(elements) > limit {
		return errSemanticAmbiguous
	}
	return nil
}
