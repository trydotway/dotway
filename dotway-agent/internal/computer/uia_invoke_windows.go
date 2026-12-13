package computer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	uiaPatternInvoke = 10000 // UIA_InvokePatternId
	uiaInvokeMethod  = 3     // IUIAutomationInvokePattern::Invoke
)

var uiaInvokeIID = windows.GUID{Data1: 0xfb377fbe, Data2: 0x8ea6, Data3: 0x46d5,
	Data4: [8]byte{0x9c, 0x73, 0x64, 0x99, 0x64, 0x2d, 0x30, 0x59}}

// windowsUIAInvoker is production implementation code but is intentionally not
// embedded in winDesktop. Native qualification must pass before New()
// exposes SemanticInvoker to callers.
type windowsUIAInvoker struct{}

var _ SemanticInvoker = windowsUIAInvoker{}

const (
	// uiaInvokeQualified stays false until the T902 native fixture and the
	// desktop_use end-to-end invoke check pass on the exact candidate.
	uiaInvokeQualified = false
	// fixtureUIAInvokeExpose lets a consented native run expose the invoker
	// through New() to qualify the whole desktop_use path before enablement.
	fixtureUIAInvokeExpose = "DOTWAY_NATIVE_FIXTURE_UIA_INVOKE_EXPOSE"
)

func uiaInvokeEnabled() bool {
	return uiaInvokeQualified || os.Getenv(fixtureUIAInvokeExpose) == "1"
}

// winDesktopInvoke is winDesktop plus the qualification-gated UIA invoker.
type winDesktopInvoke struct {
	winDesktop
	windowsUIAInvoker
}

var _ SemanticInvoker = winDesktopInvoke{}

// describeLive bypasses the tree's property cache for the final comparison.
func (n uiaNode) describeLive(ctx context.Context) (SemanticElement, bool, error) {
	return n.describeCurrent(ctx)
}

func prepareUIAInvoke(ctx context.Context, node semanticTreeNode) (func(context.Context) error, func(), error) {
	n, ok := node.(uiaNode)
	if !ok || n.object == nil {
		return nil, nil, ErrScopeDenied
	}
	if allowed, err := n.object.provenNonPassword(ctx); err != nil || !allowed {
		return nil, nil, errors.Join(ErrScopeDenied, err)
	}
	pattern, err := n.object.interfaceAt(ctx, uiaGetCurrentPatternAs, uiaPatternInvoke, uintptr(unsafe.Pointer(&uiaInvokeIID)))
	if err != nil || pattern == nil {
		return nil, nil, err
	}
	dispatch := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return errors.Join(ErrInputNotSent, err)
		}
		if _, err := n.tree.window(ctx); err != nil {
			return errors.Join(ErrInputNotSent, err)
		}
		// From this call onward, an error means the provider outcome is
		// uncertain and must never be retried automatically.
		status, _, _ := syscall.SyscallN(pattern.vtable[uiaInvokeMethod], uintptr(unsafe.Pointer(pattern)))
		return uiaHRESULT("Invoke", status)
	}
	return dispatch, pattern.release, nil
}

func (windowsUIAInvoker) InvokeElement(ctx context.Context, owner Window, query SemanticQuery, nativeID string, authorize func(SemanticElement) error) error {
	notSent := func(err error) error { return errors.Join(ErrInputNotSent, err) }
	if err := validateSemanticQuery(query); err != nil {
		return notSent(err)
	}
	ctx, cancel := context.WithTimeout(ctx, SemanticTimeout)
	defer cancel()
	select {
	case uiaReaderSlot <- struct{}{}:
		defer func() { <-uiaReaderSlot }()
	default:
		return notSent(fmt.Errorf("%w: semantic provider is still busy", ErrUnavailable))
	}
	_, root, cleanup, err := openUIATree(ctx, owner, ctx.Err)
	if err != nil {
		return notSent(err)
	}
	defer cleanup()
	return invokeSemanticTree(ctx, root, query, nativeID, prepareUIAInvoke, authorize)
}
