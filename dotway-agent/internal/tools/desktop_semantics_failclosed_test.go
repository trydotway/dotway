package tools

import (
	"context"
	"errors"
	"image"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

// T902/T908 offline contract: every way an element reference can go stale or
// leave the approved scope must refuse before the provider dispatches an
// effect. These fixtures exercise the same paths the Windows UIA provider will
// use once native invoke is qualified; they do not enable native invoke.

func runV2Ctx(t *testing.T, ctx context.Context, v *visionRuntime, args map[string]any) (map[string]any, []map[string]any) {
	t.Helper()
	result, err := v.desktopUse(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	state := result.(map[string]any)["structuredContent"].(map[string]any)
	return state, state["receipts"].([]map[string]any)
}

// readOnlySemantic hides InvokeElement, as the unqualified Windows backend does.
type readOnlySemantic struct {
	*semanticFixture
	InvokeElement struct{}
}

func TestDesktopSemanticInvokeFailsClosedBeforeEffect(t *testing.T) {
	actorA := engine.ExecutionMeta{DeviceID: "device", Actor: "actor-a"}
	actorB := engine.ExecutionMeta{DeviceID: "device", Actor: "actor-b"}
	stale, denied, unavailable := "STALE_ELEMENT", "SCOPE_DENIED", "UNAVAILABLE"
	cases := []struct {
		name    string
		prepare func(v *visionRuntime, f *semanticFixture, g *fakeGrants) (invokeAs *engine.ExecutionMeta, ref string)
		codes   []string
	}{
		{"foreign actor", func(*visionRuntime, *semanticFixture, *fakeGrants) (*engine.ExecutionMeta, string) {
			return &actorB, ""
		}, []string{stale}},
		{"epoch advanced", func(v *visionRuntime, _ *semanticFixture, _ *fakeGrants) (*engine.ExecutionMeta, string) {
			v.invalidateFrame()
			return nil, ""
		}, []string{stale}},
		{"reference expired", func(v *visionRuntime, _ *semanticFixture, _ *fakeGrants) (*engine.ExecutionMeta, string) {
			v.semantic.expires = time.Now().Add(-time.Second)
			return nil, ""
		}, []string{stale}},
		{"unknown reference", func(*visionRuntime, *semanticFixture, *fakeGrants) (*engine.ExecutionMeta, string) {
			return nil, strings.Repeat("ab", 16)
		}, []string{stale}},
		{"scope revoked before dispatch", func(_ *visionRuntime, f *semanticFixture, g *fakeGrants) (*engine.ExecutionMeta, string) {
			delete(g.granted, f.window.ScopeID)
			g.generation++
			return nil, ""
		}, []string{stale, denied}},
		{"scope revoked at provider authorization", func(_ *visionRuntime, f *semanticFixture, g *fakeGrants) (*engine.ExecutionMeta, string) {
			f.beforeInvoke = func() { delete(g.granted, f.window.ScopeID); g.generation++ }
			return nil, ""
		}, []string{stale, denied}},
		{"window replaced at provider authorization", func(_ *visionRuntime, f *semanticFixture, g *fakeGrants) (*engine.ExecutionMeta, string) {
			other := f.window
			other.WindowID = strings.Repeat("e", 32)
			other.PID++
			f.beforeInvoke = func() { f.activeWindow = func() computer.Window { return other } }
			return nil, ""
		}, []string{stale, denied, "UNCONTROLLABLE_WINDOW", "TARGET_OUTSIDE_WINDOW"}},
		{"target no longer invocable", func(_ *visionRuntime, f *semanticFixture, _ *fakeGrants) (*engine.ExecutionMeta, string) {
			f.invoke.CanInvoke = false
			return nil, ""
		}, []string{stale}},
		{"target moved", func(_ *visionRuntime, f *semanticFixture, _ *fakeGrants) (*engine.ExecutionMeta, string) {
			f.invoke.Bounds = f.invoke.Bounds.Add(image.Pt(5, 0))
			return nil, ""
		}, []string{stale}},
		{"target renamed", func(_ *visionRuntime, f *semanticFixture, _ *fakeGrants) (*engine.ExecutionMeta, string) {
			f.invoke.Name = "Formula Bar"
			return nil, ""
		}, []string{stale}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, f, g := newSemanticFixture()
			find := engine.WithExecutionMeta(t.Context(), actorA)
			ref := findSemanticFixture(t, find, v)
			invokeAs, override := tc.prepare(v, f, g)
			if override != "" {
				ref = override
			}
			ctx := find
			if invokeAs != nil {
				ctx = engine.WithExecutionMeta(t.Context(), *invokeAs)
			}
			state, receipts := runV2Ctx(t, ctx, v, v2Args(map[string]any{"type": "invoke", "element_ref": ref}))
			assertSemanticInvokeRefused(t, state, receipts, f, tc.codes)
		})
	}

	t.Run("not invocable when observed", func(t *testing.T) {
		v, f, _ := newSemanticFixture()
		f.found[0].CanInvoke = false
		ref := findSemanticFixture(t, t.Context(), v)
		state, receipts := runV2Ctx(t, t.Context(), v, v2Args(map[string]any{"type": "invoke", "element_ref": ref}))
		assertSemanticInvokeRefused(t, state, receipts, f, []string{denied})
	})

	t.Run("provider without qualified invoke", func(t *testing.T) {
		v, f, _ := newSemanticFixture()
		ref := findSemanticFixture(t, t.Context(), v)
		v.backend = readOnlySemantic{semanticFixture: f}
		if _, ok := v.backend.(computer.SemanticInvoker); ok {
			t.Fatal("read-only fixture still exposes invoke")
		}
		state, receipts := runV2Ctx(t, t.Context(), v, v2Args(map[string]any{"type": "invoke", "element_ref": ref}))
		assertSemanticInvokeRefused(t, state, receipts, f, []string{unavailable})
	})
}

func assertSemanticInvokeRefused(t *testing.T, state map[string]any, receipts []map[string]any, f *semanticFixture, codes []string) {
	t.Helper()
	if f.invocations != 0 || state["effect_dispatched"] == true ||
		(len(receipts) > 0 && receipts[0]["effect_dispatched"] == true) {
		t.Fatalf("effect dispatched despite refusal: invocations=%d state=%#v", f.invocations, state)
	}
	code, _ := state["code"].(string)
	for _, want := range codes {
		if code == want {
			return
		}
	}
	t.Fatalf("refusal code %q, want one of %v (state %#v)", code, codes, state)
}

func TestDesktopSemanticAmbiguousIdentityIsNeverReferenced(t *testing.T) {
	v, f, _ := newSemanticFixture()
	twin := f.found[0]
	twin.Bounds = twin.Bounds.Add(image.Pt(0, 30))
	f.found = []computer.SemanticElement{f.found[0], twin}
	result, err := v.desktopFindElements(t.Context(), map[string]any{"name": "Name Box", "limit": 4})
	if err != nil {
		t.Fatal(err)
	}
	rows := result.(map[string]any)["structuredContent"].(map[string]any)["elements"].([]map[string]any)
	if len(rows) != 0 {
		t.Fatalf("ambiguous native identity produced a reference: %+v", rows)
	}
}

func TestDesktopSemanticExpiredReferenceIsNotRead(t *testing.T) {
	v, f, _ := newSemanticFixture()
	ref := findSemanticFixture(t, t.Context(), v)
	v.semantic.expires = time.Now().Add(-time.Second)
	if result, err := v.desktopReadValue(t.Context(), map[string]any{"element_ref": ref}); result != nil ||
		!errors.Is(err, errStaleSemantic) || f.readCount != 0 {
		t.Fatalf("expired reference was read: %v / %v / %d", result, err, f.readCount)
	}
}

func TestDesktopSemanticVerifyFailsClosedOnStaleOrForeignValue(t *testing.T) {
	stale, denied := "STALE_ELEMENT", "SCOPE_DENIED"
	cases := []struct {
		name    string
		prepare func(v *visionRuntime, f *semanticFixture, g *fakeGrants)
		codes   []string
		reads   int
	}{
		{
			name: "epoch advanced",
			prepare: func(v *visionRuntime, _ *semanticFixture, _ *fakeGrants) {
				v.invalidateFrame()
			},
			codes: []string{stale}, reads: 0,
		},
		{
			name: "reference expired",
			prepare: func(v *visionRuntime, _ *semanticFixture, _ *fakeGrants) {
				v.semantic.expires = time.Now().Add(-time.Second)
			},
			codes: []string{stale}, reads: 0,
		},
		{
			name: "scope revoked before verify",
			prepare: func(_ *visionRuntime, f *semanticFixture, g *fakeGrants) {
				delete(g.granted, f.window.ScopeID)
				g.generation++
			},
			codes: []string{stale, denied}, reads: 0,
		},
		{
			name: "scope revoked during provider read",
			prepare: func(_ *visionRuntime, f *semanticFixture, g *fakeGrants) {
				f.beforeRead = func() {
					delete(g.granted, f.window.ScopeID)
					g.generation++
				}
			},
			codes: []string{stale, denied}, reads: 1,
		},
		{
			name: "element replaced during read",
			prepare: func(_ *visionRuntime, f *semanticFixture, _ *fakeGrants) {
				f.read.Element.NativeID = "replacement-control"
			},
			codes: []string{stale}, reads: 1,
		},
		{
			name: "foreign element returned",
			prepare: func(_ *visionRuntime, f *semanticFixture, _ *fakeGrants) {
				f.read.Element.Owner.WindowID = "foreign-window"
			},
			codes: []string{denied}, reads: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, f, g := newSemanticFixture()
			ref := findSemanticFixture(t, t.Context(), v)
			tc.prepare(v, f, g)
			state, receipts := runV2Ctx(t, t.Context(), v, v2Args(map[string]any{"type": "verify", "condition": map[string]any{
				"value_equals": map[string]any{"element_ref": ref, "value": f.read.Text},
			}}))
			code, _ := state["code"].(string)
			matched := false
			for _, want := range tc.codes {
				matched = matched || code == want
			}
			if !matched || f.readCount != tc.reads || state["effect_dispatched"] == true ||
				(len(receipts) > 0 && receipts[0]["effect_dispatched"] == true) {
				t.Fatalf("verify refusal code=%q reads=%d state=%#v receipts=%#v", code, f.readCount, state, receipts)
			}
		})
	}
}

func TestDesktopSemanticVerifyRejectsInvalidPatternBeforeExecution(t *testing.T) {
	ref := strings.Repeat("1", 32)
	for _, pattern := range []string{"", "(", strings.Repeat("x", 257)} {
		condition := map[string]any{"value_matches": map[string]any{"element_ref": ref, "pattern": pattern}}
		if _, _, err := parseCondition(condition, false); err == nil {
			t.Fatalf("invalid semantic pattern accepted: %q", pattern)
		}
	}
}
