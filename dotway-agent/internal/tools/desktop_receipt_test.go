package tools

import (
	"context"
	"errors"
	"testing"

	"dotway.dev/agent/internal/computer"
)

func TestDesktopActivationThenBlockedCannotBeReplayed(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	f.activateWin = f.window
	f.hit = computer.Window{ScopeID: "foreign", Controllable: true}
	_, state, receipts := runV2(t, v, v2Args(
		map[string]any{"type": "activate", "scope_id": f.window.ScopeID},
		map[string]any{"type": "click", "x": 2, "y": 2},
	))
	if receipts[0]["phase"] != phaseDispatched || receipts[0]["input_dispatched"] != false ||
		receipts[0]["effect_dispatched"] != true || state["effect_dispatched"] != true ||
		state["retryable"] != false || state["verified"] != 0 || f.clicks != 0 {
		t.Fatalf("unexpected batch: %#v", state)
	}
}

func TestDesktopUnverifiedNativeActivationRecordsEffect(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	f.activateWin = f.window
	v.backend = unverifiedActivationFixture{f}
	_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "activate", "scope_id": f.window.ScopeID}))
	if state["code"] != "ACTIVATION_UNVERIFIED" || state["retryable"] != false ||
		receipts[0]["phase"] != phaseUnknown || receipts[0]["input_dispatched"] != false ||
		receipts[0]["effect_dispatched"] != true {
		t.Fatalf("unexpected activation receipt: %#v", state)
	}
}

type unverifiedActivationFixture struct{ *scopedFixture }

func (unverifiedActivationFixture) ActivateScoped(_ context.Context, _ computer.AppTarget, _ func(computer.Window) error) (computer.Window, error) {
	return computer.Window{}, errors.Join(computer.ErrActivationEffect, computer.ErrActivationDenied)
}

func TestDesktopOnlySuccessfulVerificationIncrementsVerified(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	args := v2Args(
		map[string]any{"type": "key", "keys": "enter"},
		map[string]any{"type": "verify", "condition": map[string]any{"window_in_scope": true}},
		map[string]any{"type": "verify", "condition": map[string]any{"title_contains": "missing fixture"}},
	)
	_, state, receipts := runV2(t, v, args)
	if state["verified"] != 1 || receipts[0]["phase"] != phaseDispatched ||
		receipts[1]["phase"] != phaseVerified || receipts[2]["phase"] != phaseVerifyFail {
		t.Fatalf("unexpected verification count or receipts: %#v", state)
	}
}
