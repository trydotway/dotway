package tools

import (
	"context"
	"image"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
)

type captureFamilyFixture struct {
	*scopedFixture
	probes   []computer.Window
	observed [][]bool
}

func (f *captureFamilyFixture) CaptureScoped(ctx context.Context, rect image.Rectangle, allow func(computer.Window) bool) (image.Image, error) {
	decisions := make([]bool, len(f.probes))
	for i, w := range f.probes {
		decisions[i] = allow(w)
	}
	f.observed = append(f.observed, decisions)
	return f.scopedFixture.CaptureScoped(ctx, rect, allow)
}

// A device-wide grant must not widen an explicitly pinned request into
// pixels from unrelated applications or independent sibling windows.
func TestDesktopUseV2BoundCaptureNarrowsDeviceGrant(t *testing.T) {
	for _, mode := range []string{"window", "region", "thumb", "delta", "full"} {
		t.Run(mode, func(t *testing.T) {
			v, f, g := newScopedFixture()
			f.window.RootOwnerID = f.window.WindowID
			own := f.window
			foreign := own
			foreign.ScopeID = strings.Repeat("b", 32)
			foreign.WindowID = strings.Repeat("2", 32)
			foreign.RootOwnerID = foreign.WindowID
			sibling := own
			sibling.WindowID = strings.Repeat("3", 32)
			sibling.RootOwnerID = sibling.WindowID
			popup := own
			popup.WindowID = strings.Repeat("4", 32)
			g.granted[own.ScopeID] = true
			g.granted[foreign.ScopeID] = true
			backend := &captureFamilyFixture{scopedFixture: f, probes: []computer.Window{own, foreign, sibling, popup}}
			v.backend = backend
			args := v2Args(map[string]any{"type": "key", "keys": "escape"})
			args["expected_scope"] = own.ScopeID
			args["settle"] = fastSettle
			obs := map[string]any{"mode": mode, "max_edge": 256}
			if mode == "region" {
				obs["region"] = map[string]any{"x": 20, "y": 20, "width": 200, "height": 150}
			}
			args["observe"] = obs
			_, state, _ := runV2(t, v, args)
			if state["status"] != "ready" || len(backend.observed) < 2 {
				t.Fatalf("capture/settle did not run: %#v", state)
			}
			for _, decisions := range backend.observed {
				if !decisions[0] || decisions[1] || decisions[2] || !decisions[3] {
					t.Fatalf("bound capture grant = %v, want own + owned popup only", decisions)
				}
			}
		})
	}
}

func TestDesktopUseV2UnboundCapturePreservesDeviceGrant(t *testing.T) {
	v, f, g := newScopedFixture()
	other := f.window
	other.ScopeID = strings.Repeat("b", 32)
	other.WindowID = strings.Repeat("2", 32)
	g.granted[f.window.ScopeID] = true
	g.granted[other.ScopeID] = true
	backend := &captureFamilyFixture{scopedFixture: f, probes: []computer.Window{f.window, other}}
	v.backend = backend
	_, state, _ := runV2(t, v, v2Args(map[string]any{"type": "observe"}))
	if state["status"] != "ready" || len(backend.observed) != 1 || !backend.observed[0][0] || !backend.observed[0][1] {
		t.Fatalf("unbound device grant changed: %#v %v", state, backend.observed)
	}
}
