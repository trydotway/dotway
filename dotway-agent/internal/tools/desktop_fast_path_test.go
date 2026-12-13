package tools

import "testing"

func typingBatch(actions ...map[string]any) map[string]any {
	list := make([]any, len(actions))
	for i, a := range actions {
		list[i] = a
	}
	args := v2Args(list...)
	args["settle"] = fastSettle
	return args
}

// FR-082: consecutive keyboard input into the same top-level window settles
// once, at the end of the chain.
func TestDesktopUseV2DefersSettleBetweenKeyboardActions(t *testing.T) {
	f := newV2Fixture()
	f.window.RootOwnerID = f.window.WindowID
	repaintOnType(f)
	v := &visionRuntime{backend: f}
	_, state, receipts := runV2(t, v, typingBatch(
		map[string]any{"type": "type", "text": "W1\t12", "tab": "key", "commit": "enter"},
		map[string]any{"type": "type", "text": "W2\t18", "tab": "key", "commit": "enter"},
		map[string]any{"type": "key", "keys": "down"},
		map[string]any{"type": "type", "text": "W3", "commit": "enter"},
	))
	if state["status"] != "ready" || state["completed"] != 4 {
		t.Fatalf("batch failed: %#v", state)
	}
	for i := 0; i < 3; i++ {
		if receipts[i]["settle_deferred"] != true || receipts[i]["settle"] != nil || receipts[i]["phase"] != phaseDispatched {
			t.Fatalf("receipt %d should defer its settle: %#v", i, receipts[i])
		}
	}
	if receipts[3]["settle_deferred"] != nil || receipts[3]["phase"] != phaseSettled {
		t.Fatalf("the last action must settle: %#v", receipts[3])
	}
	if state["summary"] != "ready 4/4, 3 settles deferred" {
		t.Fatalf("summary = %q", state["summary"])
	}
}

func TestDesktopUseV2AlwaysSettlesDialogsAndChords(t *testing.T) {
	f := newV2Fixture()
	f.window.RootOwnerID = "99999999999999999999999999999999" // a dialog owned by another window
	v := &visionRuntime{backend: f}
	_, _, receipts := runV2(t, v, typingBatch(
		map[string]any{"type": "type", "text": "A3:C9", "commit": "enter"},
		map[string]any{"type": "type", "text": "x"},
	))
	if receipts[0]["settle_deferred"] != nil || receipts[0]["phase"] != phaseSettled {
		t.Fatalf("typing into a dialog must settle: %#v", receipts[0])
	}

	f.window.RootOwnerID = f.window.WindowID
	for _, keys := range []string{"ctrl+g", "alt+f1", "f12", "escape"} {
		_, _, receipts = runV2(t, v, typingBatch(
			map[string]any{"type": "key", "keys": keys},
			map[string]any{"type": "type", "text": "x"},
		))
		if receipts[0]["settle_deferred"] != nil {
			t.Fatalf("%s may open or close a window and must settle: %#v", keys, receipts[0])
		}
	}
	_, _, receipts = runV2(t, v, typingBatch(
		map[string]any{"type": "key", "keys": "down", "settle": fastSettle},
		map[string]any{"type": "type", "text": "x"},
	))
	if receipts[0]["settle_deferred"] != nil {
		t.Fatalf("an explicit settle must be honoured: %#v", receipts[0])
	}
}

// FR-083: a frame that was current when the batch began stays usable for
// image-space pointer actions after this batch's own input, in the same
// window with the same geometry; a frame older than the batch does not.
func TestDesktopUseV2CarriesBatchStartFrameAfterOwnInput(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	if _, state, _ := runV2(t, v, v2Args(map[string]any{"type": "observe", "mode": "window", "max_edge": 300})); state["status"] != "ready" {
		t.Fatalf("observe failed: %#v", state)
	}
	_, state, receipts := runV2(t, v, v2Args(
		map[string]any{"type": "key", "keys": "ctrl+home"},
		map[string]any{"type": "click", "x": 10, "y": 20, "space": "image"},
	))
	if state["status"] != "ready" || f.clicks != 1 || receipts[1]["frame_carried"] != true {
		t.Fatalf("click after own input should use the batch-start frame: clicks=%d %#v", f.clicks, state)
	}
	_, state, _ = runV2(t, v, v2Args(map[string]any{"type": "click", "x": 10, "y": 20, "space": "image"}))
	if state["code"] != "STALE_FRAME" || f.clicks != 1 {
		t.Fatalf("a frame older than the batch must stay stale: %#v", state)
	}
}
