package computer

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

// T902 production Windows UIA invoke adapter is compiled into the Agent but is not exposed by New() until this native fixture qualifies it.

const (
	fixtureUIAInvoke   = "DOTWAY_NATIVE_FIXTURE_UIA_INVOKE"
	fixtureUIAButton   = "Dotway fixture invoke"
	fixtureUIAButtonID = 503
)

// Opt-in: an isolated, consented local Windows session with the native
// fixture lease. It invokes only the fixture's own button.
func TestNativeUIAInvokeFixture(t *testing.T) {
	if os.Getenv(fixtureMode) != "consented" || os.Getenv(fixtureUIAMode) != "1" || os.Getenv(fixtureUIAInvoke) != "1" {
		t.Skip("UI Automation invoke needs an explicit isolated native fixture run")
	}
	if _, _, err := nativeFixturePreflight(t.Context(), "consented"); err != nil {
		t.Fatal(err)
	}
	title := fmt.Sprintf("Dotway UI Automation invoke fixture %d", os.Getpid())
	child := startNativeChild(t, title)
	ready := child.next(t, "ready")
	desktop := New()
	if _, ok := desktop.(SemanticInvoker); ok {
		t.Fatal("production backend exposes unqualified invoke")
	}
	waitNativeForeground(t, desktop, title, ready.Window)
	ctx := t.Context()
	owner, err := desktop.ActiveWindow(ctx)
	if err != nil || owner.PID != child.cmd.Process.Pid || owner.Title != title || owner.Bounds != ready.Window {
		t.Fatal("fixture process or foreground window could not be verified")
	}
	query := SemanticQuery{Role: "button", Name: fixtureUIAButton, Limit: 4, MaxDepth: 6}
	found, err := (windowsUIAReader{}).FindElements(ctx, owner, query, ctx.Err)
	if err != nil || len(found) != 1 {
		t.Fatalf("expected the fixture button once, got %d / %v", len(found), err)
	}
	target := found[0]
	invoker := windowsUIAInvoker{}
	matches := func(element SemanticElement) error {
		if !element.CanInvoke || !element.SameTarget(target) {
			return ErrScopeDenied
		}
		return nil
	}
	foreign := owner
	foreign.WindowID = "foreign-window"
	for name, refused := range map[string]func() error{
		"revoked": func() error {
			return invoker.InvokeElement(ctx, owner, query, target.NativeID, func(SemanticElement) error { return ErrScopeDenied })
		},
		"unknown element": func() error { return invoker.InvokeElement(ctx, owner, query, "not-a-runtime-id", matches) },
		"foreign window":  func() error { return invoker.InvokeElement(ctx, foreign, query, target.NativeID, matches) },
	} {
		if err := refused(); !errors.Is(err, ErrInputNotSent) {
			t.Fatalf("%s invoke was not refused before effect: %v", name, err)
		}
	}
	if err := invoker.InvokeElement(ctx, owner, query, target.NativeID, matches); err != nil {
		t.Fatalf("authorized fixture invoke failed: %v", err)
	}
	child.next(t, "invoked")
	// Exactly one effect: the refused calls above must not have dispatched.
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case event := <-child.events:
			if event.Kind == "invoked" || event.Kind == "extra_input" {
				t.Fatalf("unexpected extra fixture effect: %s", event.Kind)
			}
		case <-timer.C:
			return
		}
	}
}
