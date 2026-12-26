package agentctl

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestCoreLive drives the App's own controller and switch against a real core.
// scripts/qa/cli-acceptance.sh runs it as a separate user account:
//
//	DOTWAY_CORE_LIVE_AGENT  the dotway-agent inside the App
//	DOTWAY_CORE_LIVE_STEPS  on, off (the switch), connected, stopped (what the App shows)
func TestCoreLive(t *testing.T) {
	agent := os.Getenv("DOTWAY_CORE_LIVE_AGENT")
	if agent == "" {
		t.Skip("set DOTWAY_CORE_LIVE_AGENT on a computer that is only for tests")
	}
	cfg, err := ResolveRegisteredProfile(t.Context(), Config{AgentPath: agent})
	if err != nil {
		t.Fatal(err)
	}
	controller, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan ConnectionResult, 1)
	manager := NewConnectionManager(controller, func(result ConnectionResult) { finished <- result })
	var status Status
	for _, step := range strings.Split(os.Getenv("DOTWAY_CORE_LIVE_STEPS"), ",") {
		want := step == "on" || step == "connected"
		if step == "on" || step == "off" {
			manager.Request(want)
			select {
			case result := <-finished:
				if result.Err != nil {
					t.Fatalf("%s: %v (%s)", step, result.Err, result.Message())
				}
			case <-time.After(90 * time.Second):
				t.Fatalf("%s: no answer from the core", step)
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		status, err = controller.Status(ctx)
		cancel()
		if shown, _ := status.Presentation(); err != nil || status.Connected() != want || (shown == "Connected") != want {
			t.Fatalf("%s: the App shows %q (%v)", step, shown, err)
		}
	}
	t.Logf("managed_by=%s running=%s hand_over=%v", status.ManagedBy, status.RunningVersion(), status.NeedsCore())
}
