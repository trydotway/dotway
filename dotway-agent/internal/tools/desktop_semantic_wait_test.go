package tools

import (
	"encoding/json"
	"image"
	"strings"
	"testing"
)

const waitText = "fixture-ready"

func semanticWaitArgs(ref string, region image.Rectangle, timeout int) map[string]any {
	return v2Args(map[string]any{"type": "wait_for", "timeout_ms": timeout, "condition": map[string]any{
		"text_in_region": map[string]any{"rect": map[string]any{
			"x": region.Min.X, "y": region.Min.Y, "width": region.Dx(), "height": region.Dy(),
		}, "element_ref": ref, "text": waitText},
	}})
}

func TestDesktopSemanticTextWaitMatchesWithoutDispatchOrValue(t *testing.T) {
	v, fixture, _ := newSemanticFixture()
	ref := findSemanticFixture(t, t.Context(), v)
	fixture.read.Text = strings.ToUpper(waitText)
	fixture.beforeRead = func() {
		if fixture.readCount == 2 {
			fixture.read.Text = "waiting complete: " + waitText + " (private value)"
		}
	}
	response, state, receipts := runV2(t, v, semanticWaitArgs(ref, image.Rect(8, 8, 82, 26), 2000))
	if state["status"] != "ready" || receipts[0]["phase"] != phaseCompleted || fixture.readCount != 2 {
		t.Fatalf("wait did not reach the second in-scope probe: %#v / reads=%d", state, fixture.readCount)
	}
	assertSemanticWaitPassive(t, fixture, response, receipts[0])
}

func TestDesktopSemanticTextWaitFailsClosed(t *testing.T) {
	window := image.Rect(8, 8, 82, 26)
	for _, tc := range []struct {
		name   string
		code   string
		phase  string
		rect   image.Rectangle
		probes int
		setup  func(*visionRuntime, *semanticFixture, *fakeGrants)
	}{
		{name: "partial element", code: "SCOPE_DENIED", phase: phaseBlocked, rect: image.Rect(11, 8, 82, 26)},
		{name: "extends outside window", code: "SCOPE_DENIED", phase: phaseBlocked, rect: image.Rect(-1, 8, 82, 26)},
		{name: "no semantic provider", code: "UNAVAILABLE", phase: phaseBlocked,
			setup: func(v *visionRuntime, f *semanticFixture, _ *fakeGrants) { v.backend = f.scopedFixture }},
		{name: "stale epoch", code: "STALE_ELEMENT", phase: phaseBlocked,
			setup: func(v *visionRuntime, _ *semanticFixture, _ *fakeGrants) { v.invalidateFrame() }},
		{name: "other window of approved app", code: "STALE_ELEMENT", phase: phaseBlocked,
			setup: func(_ *visionRuntime, f *semanticFixture, _ *fakeGrants) { f.window.WindowID = "other-window" }},
		{name: "foreign value returned", code: "SCOPE_DENIED", phase: phaseBlocked, probes: 1,
			setup: func(_ *visionRuntime, f *semanticFixture, _ *fakeGrants) {
				f.read.Element.Owner.WindowID = "foreign-window"
			}},
		{name: "scope revoked during read", code: "STALE_ELEMENT", phase: phaseBlocked, probes: 1,
			setup: func(_ *visionRuntime, f *semanticFixture, g *fakeGrants) {
				f.beforeRead = func() {
					delete(g.granted, f.window.ScopeID)
					g.generation++
				}
			}},
		{name: "deadline with no match", code: "WAIT_TIMEOUT", phase: phaseVerifyFail, probes: -1,
			setup: func(_ *visionRuntime, f *semanticFixture, _ *fakeGrants) {
				f.read.Text = strings.ToUpper(waitText)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, fixture, grants := newSemanticFixture()
			ref := findSemanticFixture(t, t.Context(), v)
			fixture.read.Text = "private value " + waitText
			if tc.setup != nil {
				tc.setup(v, fixture, grants)
			}
			region := tc.rect
			if region.Empty() {
				region = window
			}
			args := semanticWaitArgs(ref, region, 100)
			args["actions"] = append(args["actions"].([]any), map[string]any{"type": "key", "keys": "enter"})
			response, state, receipts := runV2(t, v, args)
			if state["code"] != tc.code || receipts[0]["phase"] != tc.phase || receipts[1]["phase"] != phaseSkipped {
				t.Fatalf("unexpected wait failure: %#v", state)
			}
			if tc.probes >= 0 && fixture.readCount != tc.probes || tc.probes < 0 && fixture.readCount < 1 {
				t.Fatalf("unexpected probes: %d", fixture.readCount)
			}
			assertSemanticWaitPassive(t, fixture, response, receipts[0])
		})
	}
}

func assertSemanticWaitPassive(t *testing.T, fixture *semanticFixture, response, receipt map[string]any) {
	t.Helper()
	if fixture.masked != 0 || fixture.captures != 0 || fixture.invocations != 0 || len(fixture.events) != 0 ||
		receipt["input_dispatched"] != false || receipt["effect_dispatched"] != false {
		t.Fatalf("semantic wait captured or dispatched: %#v", response)
	}
	raw, err := json.Marshal(response)
	if err != nil || strings.Contains(string(raw), "private value") || strings.Contains(string(raw), waitText) ||
		strings.Contains(string(raw), "foreign-window") {
		t.Fatalf("semantic wait disclosed text or foreign metadata: %s / %v", raw, err)
	}
}

func TestDesktopSemanticTextWaitValidatesCondition(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field string
		value any
	}{
		{name: "invalid ref", field: "element_ref", value: "window-id"},
		{name: "empty rect", field: "rect", value: map[string]any{"x": 0, "y": 0, "width": 0, "height": 50}},
		{name: "empty text", field: "text", value: ""},
		{name: "oversize text", field: "text", value: strings.Repeat("é", 129)},
		{name: "invalid UTF-8", field: "text", value: string([]byte{255})},
		{name: "NUL text", field: "text", value: "load\x00ed"},
		{name: "extra field", field: "ocr_fallback", value: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := semanticWaitArgs(strings.Repeat("1", 32), image.Rect(0, 0, 100, 50), 100)
			condition := args["actions"].([]any)[0].(map[string]any)["condition"].(map[string]any)
			condition["text_in_region"].(map[string]any)[tc.field] = tc.value
			if _, _, err := parseCondition(condition, true); err == nil {
				t.Fatal("invalid text wait accepted")
			}
		})
	}
	args := semanticWaitArgs(strings.Repeat("1", 32), image.Rect(0, 0, 100, 50), 100)
	condition := args["actions"].([]any)[0].(map[string]any)["condition"]
	if _, _, err := parseCondition(condition, false); err == nil {
		t.Fatal("text wait accepted as verify")
	}
}
