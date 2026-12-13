package computer

import (
	"context"
	"errors"
	"fmt"
)

// semanticLiveDescriber lets a provider bypass any property cache for the
// final pre-dispatch comparison.
type semanticLiveDescriber interface {
	describeLive(context.Context) (SemanticElement, bool, error)
}

type semanticInvokePrepare func(context.Context, semanticTreeNode) (dispatch func(context.Context) error, release func(), err error)

// invokeSemanticTree re-resolves an observed element and dispatches exactly
// once only after live identity, ownership and caller authorization checks.
// Every refusal before provider dispatch wraps ErrInputNotSent. Errors returned
// by the provider after dispatch are outcome-unknown and must not be retried.
func invokeSemanticTree(ctx context.Context, root semanticTreeNode, query SemanticQuery, nativeID string,
	prepare semanticInvokePrepare, authorize func(SemanticElement) error) error {
	notSent := func(err error) error { return errors.Join(ErrInputNotSent, err) }
	if nativeID == "" || prepare == nil || authorize == nil {
		return notSent(ErrScopeDenied)
	}
	found, err := findSemanticTree(ctx, root, query)
	if err != nil {
		return notSent(err)
	}
	count := 0
	for _, element := range found {
		if element.NativeID == nativeID {
			count++
		}
	}
	if count != 1 {
		return notSent(fmt.Errorf("%w: invoke target did not resolve exactly once", ErrUnavailable))
	}

	dispatched := false
	var outcome error
	err = walkSemanticTree(ctx, root, query, func(node semanticTreeNode, current SemanticElement) (bool, error) {
		if current.NativeID != nativeID {
			return false, nil
		}
		dispatch, release, err := prepare(ctx, node)
		if release != nil {
			defer release()
		}
		if err != nil {
			return true, err
		}
		if dispatch == nil {
			return true, fmt.Errorf("%w: element does not support invoke", ErrScopeDenied)
		}
		current.CanInvoke = true
		if err := authorize(current); err != nil {
			return true, err
		}
		describe := node.describe
		if live, ok := node.(semanticLiveDescriber); ok {
			describe = live.describeLive
		}
		after, visible, err := describe(ctx)
		if err != nil {
			return true, err
		}
		after.CanInvoke = true
		if !visible || !after.SameTarget(current) {
			return true, ErrScopeDenied
		}
		if allowed, err := node.owned(ctx); err != nil || !allowed {
			return true, errors.Join(ErrScopeDenied, err)
		}
		if err := ctx.Err(); err != nil {
			return true, err
		}
		dispatched = true
		outcome = dispatch(ctx)
		return true, nil
	})
	if dispatched {
		return outcome
	}
	if err == nil {
		err = fmt.Errorf("%w: invoke target could not be resolved again", ErrUnavailable)
	}
	return notSent(err)
}
