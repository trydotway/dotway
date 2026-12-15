package agentctl

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestConnectStatusProbeHasShortDeadlineAndCanRetry(t *testing.T) {
	backend := connectionFixture(true, true, false)
	backend.hooks["status"] = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	completed := make(chan ConnectionResult, 2)
	manager := NewConnectionManager(backend, nil, func(result ConnectionResult) { completed <- result })
	started := time.Now()
	manager.Request(true)
	select {
	case result := <-completed:
		if !errors.Is(result.Err, context.DeadlineExceeded) {
			t.Fatalf("unbounded probe did not produce timeout: %+v", result)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("status inherited enrollment's ten-minute timeout")
	}
	if time.Since(started) > 6*time.Second || manager.State().Pending {
		t.Fatal("status timeout left connection pending")
	}
	backend.mu.Lock()
	if backend.counts["start"] != 0 || backend.counts["enroll"] != 0 {
		t.Error("failed status started or enrolled an Agent")
	}
	delete(backend.hooks, "status")
	backend.mu.Unlock()
	manager.Request(true)
	waitSettled(t, manager)
	checkConnection(t, backend, true)
}
