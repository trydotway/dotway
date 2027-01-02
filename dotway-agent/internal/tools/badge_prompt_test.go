package tools

import (
	"context"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

type promptIndicatorFixture struct {
	decision *computer.PromptDecision
	lease    *goldenLease
}

func (f *promptIndicatorFixture) BeginControl(_ context.Context, r computer.ControlIndicatorRequest) (computer.ControlLease, error) {
	f.decision = r.Prompt
	f.lease = &goldenLease{stop: make(chan struct{})}
	return f.lease, nil
}
func promptContext(t *testing.T, actor string) context.Context {
	return engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: actor, DeviceID: "device", SessionID: "session", ComputerUse: true})
}
func promptArgs() map[string]any {
	return map[string]any{"request_id": "ask-1", "question": "Ready?", "options": []any{map[string]any{"id": "yes", "label": "Continue"}, map[string]any{"id": "help", "label": "Need help"}}}
}
func promptState(t *testing.T, out any, err error) map[string]any {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return out.(map[string]any)["structuredContent"].(map[string]any)
}
func waitBadgeResult(t *testing.T, v *visionRuntime, c context.Context, id string) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		out, err := v.badgeUserStatus(c, map[string]any{"prompt_id": id})
		s := promptState(t, out, err)
		if s["status"] != "pending" {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("prompt did not settle")
	return nil
}
func TestBadgePromptActorBoundAndIdempotent(t *testing.T) {
	f := &promptIndicatorFixture{}
	v := &visionRuntime{indicator: f, backend: goldenBackend{}, blocked: func() bool { return false }}
	c := promptContext(t, "owner")
	out, err := v.askBadgeUser(c, promptArgs())
	s := promptState(t, out, err)
	id := s["prompt_id"].(string)
	if s["status"] != "pending" || !v.promptWaiting() || f.decision == nil {
		t.Fatal(s)
	}
	out, err = v.askBadgeUser(c, promptArgs())
	if promptState(t, out, err)["prompt_id"] != id {
		t.Fatal("duplicate prompt")
	}
	conflict := promptArgs()
	conflict["question"] = "different?"
	if _, err = v.askBadgeUser(c, conflict); err == nil {
		t.Fatal("conflicting duplicate")
	}
	other := promptContext(t, "other")
	if _, err = v.badgeUserStatus(other, map[string]any{"prompt_id": id}); err == nil {
		t.Fatal("other actor read")
	}
	if _, err = v.badgeUserCancel(other, map[string]any{"prompt_id": id}); err == nil {
		t.Fatal("other actor cancelled")
	}
	if !f.decision.SelectLocal(0) {
		t.Fatal("local choice")
	}
	s = waitBadgeResult(t, v, c, id)
	if s["status"] != "selected" || s["option_id"] != "yes" || !f.lease.closed.Load() || v.promptWaiting() {
		t.Fatal(s)
	}
}
func TestBadgePromptStopsWithoutApproval(t *testing.T) {
	f := &promptIndicatorFixture{}
	v := &visionRuntime{indicator: f, backend: goldenBackend{}, blocked: func() bool { return false }}
	c := promptContext(t, "owner")
	out, err := v.askBadgeUser(c, promptArgs())
	id := promptState(t, out, err)["prompt_id"].(string)
	out, err = v.badgeUserCancel(c, map[string]any{"prompt_id": id})
	if err != nil {
		t.Fatal(err)
	}
	s := waitBadgeResult(t, v, c, id)
	if s["status"] != "cancelled" || s["option_id"] != nil || !f.lease.closed.Load() {
		t.Fatal(s)
	}
}
