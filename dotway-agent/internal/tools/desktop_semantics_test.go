package tools

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

type semanticFixture struct {
	*scopedFixture
	found                  []computer.SemanticElement
	read                   computer.SemanticValue
	invoke                 computer.SemanticElement
	query                  computer.SemanticQuery
	readCount, invocations int
	beforeRead             func()
	beforeInvoke           func()
	activeWindow           func() computer.Window
	invokeErr              error
}

func (f *semanticFixture) ActiveWindow(ctx context.Context) (computer.Window, error) {
	if f.activeWindow != nil {
		return f.activeWindow(), nil
	}
	return f.scopedFixture.ActiveWindow(ctx)
}

func (f *semanticFixture) FindElements(_ context.Context, _ computer.Window, query computer.SemanticQuery, authorize func() error) ([]computer.SemanticElement, error) {
	if err := authorize(); err != nil {
		return nil, err
	}
	f.query = query
	return f.found, nil
}

func (f *semanticFixture) ReadElement(_ context.Context, _ computer.Window, _ computer.SemanticQuery, _ computer.SemanticElement, authorize func() error) (computer.SemanticValue, error) {
	if err := authorize(); err != nil {
		return computer.SemanticValue{}, err
	}
	f.readCount++
	if f.beforeRead != nil {
		f.beforeRead()
	}
	return f.read, nil
}

func (f *semanticFixture) InvokeElement(_ context.Context, _ computer.Window, query computer.SemanticQuery, _ string, authorize func(computer.SemanticElement) error) error {
	f.query = query
	if f.beforeInvoke != nil {
		f.beforeInvoke()
	}
	if err := authorize(f.invoke); err != nil {
		return errors.Join(computer.ErrInputNotSent, err)
	}
	f.invocations++
	return f.invokeErr
}

func newSemanticFixture() (*visionRuntime, *semanticFixture, *fakeGrants) {
	v, scoped, grants := newScopedFixture()
	grants.granted[scoped.window.ScopeID] = true
	element := computer.SemanticElement{
		Owner: scoped.window, NativeID: "internal-element", Role: "edit", Name: "Name Box",
		AutomationID: "fixture-name-box", Bounds: image.Rect(10, 10, 80, 25), CanInvoke: true,
	}
	foreign := element
	foreign.Owner.WindowID = "different-foreign-window"
	foreign.Name = "foreign title"
	f := &semanticFixture{scopedFixture: scoped, found: []computer.SemanticElement{element, foreign},
		read: computer.SemanticValue{Element: element, Text: "A1"}, invoke: element}
	v.backend = f
	return v, f, grants
}

func findSemanticFixture(t *testing.T, ctx context.Context, v *visionRuntime) string {
	t.Helper()
	result, err := v.desktopFindElements(ctx, map[string]any{"name": "Name Box", "limit": 2, "max_depth": 3})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(result)
	if err != nil || strings.Contains(string(raw), "foreign title") || strings.Contains(string(raw), "internal-element") {
		t.Fatalf("native metadata leaked: %s / %v", raw, err)
	}
	elements := result.(map[string]any)["structuredContent"].(map[string]any)["elements"].([]map[string]any)
	if len(elements) != 1 {
		t.Fatalf("foreign element was exposed: %+v", elements)
	}
	ref := elements[0]["element_ref"].(string)
	if text := semanticText(result); !strings.Contains(text, ref) || !strings.Contains(text, "Name Box") {
		t.Fatalf("the text block does not carry the elements: %s", text)
	}
	return ref
}

func semanticText(result any) string {
	raw, _ := json.Marshal(result.(map[string]any)["content"])
	return string(raw)
}

func TestDesktopSemanticRoleCanonicalization(t *testing.T) {
	for input, want := range map[string]string{
		"Edit": "edit", "EDIT": "edit", "ComboBox": "combo_box",
		"list-item": "list_item", "Data Grid": "data_grid",
	} {
		query, err := parseSemanticQuery(map[string]any{"role": input})
		if err != nil {
			t.Fatalf("%q: %v", input, err)
		}
		if query.Role != want {
			t.Fatalf("%q normalized to %q, want %q", input, query.Role, want)
		}
	}
}

func TestDesktopSemanticReferencesBindActorEpochAndScope(t *testing.T) {
	v, f, grants := newSemanticFixture()
	a := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{DeviceID: "device", Actor: "actor-a"})
	b := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{DeviceID: "device", Actor: "actor-b"})
	ref := findSemanticFixture(t, a, v)
	if f.query.MaxDepth != 3 || f.query.Limit != 2 {
		t.Fatalf("query bounds lost: %+v", f.query)
	}
	if _, err := v.desktopReadValue(b, map[string]any{"element_ref": ref}); !errors.Is(err, errStaleSemantic) || f.readCount != 0 {
		t.Fatalf("foreign actor read: %v / %d", err, f.readCount)
	}
	if result, err := v.desktopReadValue(a, map[string]any{"element_ref": ref}); err != nil ||
		result.(map[string]any)["structuredContent"].(map[string]any)["value"] != "A1" || !strings.Contains(semanticText(result), "A1") {
		t.Fatalf("same-actor read: %v / %v", result, err)
	}
	v.invalidateFrame()
	if _, err := v.desktopReadValue(a, map[string]any{"element_ref": ref}); !errors.Is(err, errStaleSemantic) {
		t.Fatalf("stale ref read: %v", err)
	}
	ref = findSemanticFixture(t, a, v)
	delete(grants.granted, f.window.ScopeID)
	grants.generation++
	if _, err := v.desktopReadValue(a, map[string]any{"element_ref": ref}); !errors.Is(err, errStaleSemantic) {
		t.Fatalf("revoked ref read: %v", err)
	}
}

func TestDesktopSemanticVerificationAndInvokeStayScoped(t *testing.T) {
	v, f, _ := newSemanticFixture()
	ref := findSemanticFixture(t, t.Context(), v)
	_, state, _ := runV2(t, v, v2Args(map[string]any{"type": "verify", "condition": map[string]any{
		"value_matches": map[string]any{"element_ref": ref, "pattern": "^A[0-9]+$"},
	}}))
	if state["verified"] != 1 {
		t.Fatalf("semantic verify did not match: %#v", state)
	}
	original := f.invoke
	f.invoke.Owner.WindowID = "redirected-to-foreign-window"
	args := v2Args(map[string]any{"type": "invoke", "element_ref": ref})
	_, state, _ = runV2(t, v, args)
	if state["code"] != "SCOPE_DENIED" || f.invocations != 0 {
		t.Fatalf("redirected target invoked: %#v", state)
	}
	f.invoke = original
	f.invoke.AutomationID = "replacement-control"
	_, state, _ = runV2(t, v, args)
	if state["code"] != "STALE_ELEMENT" || f.invocations != 0 {
		t.Fatalf("recycled native identifier invoked: %#v", state)
	}
	f.invoke = original
	_, state, receipts := runV2(t, v, args)
	if state["effect_dispatched"] != true || receipts[0]["phase"] != phaseDispatched ||
		state["verified"] != 0 || f.invocations != 1 {
		t.Fatalf("semantic invoke claimed verification: %#v", state)
	}
	_, state, _ = runV2(t, v, args)
	if state["code"] != "STALE_ELEMENT" || f.invocations != 1 {
		t.Fatalf("semantic reference replayed: %#v", state)
	}
}

func TestDesktopSemanticProviderUnavailableWithoutOptIn(t *testing.T) {
	v, _, _ := newScopedFixture()
	v.legacyDesktop = true
	if _, err := v.desktopFindElements(t.Context(), map[string]any{"name": "Name Box"}); !errors.Is(err, computer.ErrUnavailable) {
		t.Fatalf("missing native provider reported successful observation: %v", err)
	}
	v, f, _ := newSemanticFixture()
	ref := findSemanticFixture(t, t.Context(), v)
	f.read.Element.Owner.WindowID = "foreign"
	if _, err := v.desktopReadValue(t.Context(), map[string]any{"element_ref": ref}); !errors.Is(err, computer.ErrScopeDenied) {
		t.Fatalf("foreign value was returned: %v", err)
	}
}

func TestDesktopSemanticValueRedactedOnRevocationOrReplacement(t *testing.T) {
	v, f, grants := newSemanticFixture()
	ctx := t.Context()
	ref := findSemanticFixture(t, ctx, v)
	args := map[string]any{"element_ref": ref}
	f.read.Element.NativeID = "different-control"
	if result, err := v.desktopReadValue(ctx, args); result != nil || !errors.Is(err, errStaleSemantic) {
		t.Fatalf("returned a replaced element value: %v / %v", result, err)
	}
	f.read.Element = f.found[0]
	f.beforeRead = func() {
		delete(grants.granted, f.window.ScopeID)
		grants.generation++
	}
	if result, err := v.desktopReadValue(ctx, args); result != nil || !errors.Is(err, errStaleSemantic) {
		t.Fatalf("returned a revoked value: %v / %v", result, err)
	}
}

func TestDesktopSemanticVerifyEqualsDoesNotEchoObservedValue(t *testing.T) {
	v, f, _ := newSemanticFixture()
	f.read.Text = "synthetic confidential value"
	ref := findSemanticFixture(t, t.Context(), v)
	condition := map[string]any{"element_ref": ref, "value": "other text"}
	args := v2Args(map[string]any{"type": "verify", "condition": map[string]any{"value_equals": condition}})
	_, state, receipts := runV2(t, v, args)
	raw, err := json.Marshal(receipts)
	if err != nil || state["code"] != "VERIFY_FAILED" || strings.Contains(string(raw), f.read.Text) {
		t.Fatalf("verification mismatch behavior: %v / %s / %v", state, raw, err)
	}
	condition["value"] = f.read.Text
	_, state, _ = runV2(t, v, args)
	if state["verified"] != 1 {
		t.Fatalf("exact comparison did not verify: %#v", state)
	}
}

func TestDesktopSemanticVerifyRejectsSwitchToAnotherApprovedApp(t *testing.T) {
	v, f, grants := newSemanticFixture()
	target := f.window
	ref := findSemanticFixture(t, t.Context(), v)
	expected := f.window
	expected.ScopeID = strings.Repeat("c", 32)
	expected.WindowID = strings.Repeat("d", 32)
	expected.PID++
	grants.granted[expected.ScopeID] = true
	activeCalls := 0
	f.activeWindow = func() computer.Window {
		activeCalls++
		if activeCalls <= 2 {
			return expected
		}
		return target
	}
	args := v2Args(map[string]any{"type": "verify", "condition": map[string]any{
		"value_equals": map[string]any{"element_ref": ref, "value": f.read.Text},
	}})
	args["expected_scope"] = expected.ScopeID
	_, state, _ := runV2(t, v, args)
	if state["code"] != "STALE_ELEMENT" || f.readCount != 0 {
		t.Fatalf("read another app after window changed: %#v / %d reads", state, f.readCount)
	}
}

func TestDesktopSemanticInvokeDoesNotRetryAnUncertainEffect(t *testing.T) {
	v, f, _ := newSemanticFixture()
	ref := findSemanticFixture(t, t.Context(), v)
	f.invokeErr = errors.New("fixture provider returned an error after dispatch")
	_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "invoke", "element_ref": ref}))
	if receipts[0]["phase"] != phaseUnknown || receipts[0]["effect_dispatched"] != true ||
		state["retryable"] != false || f.invocations != 1 {
		t.Fatalf("uncertain invoke was reported as retryable: %#v / %#v", state, receipts)
	}
}
