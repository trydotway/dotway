package remote

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"dotway.dev/agent/internal/tools"
)

func TestSpec009TaskContextTransportBindsGatewayMetadataAndRedactsTitle(t *testing.T) {
	reg := tools.NewTaskContextRegistry()
	s := &session{runner: &Runner{
		config: Config{
			ApplyTaskContext: func(ctx context.Context, in TaskContextUpdate) (TaskContextAck, error) {
				ack, err := reg.Apply(ctx, tools.TaskContextUpdate{
					Actor: in.Actor, SessionID: in.SessionID, DeviceID: in.DeviceID,
					Operation: in.Operation, TaskID: in.TaskID, Revision: in.Revision, DisplayTitle: in.DisplayTitle,
				})
				return TaskContextAck{TaskID: ack.TaskID, Revision: ack.Revision, Rendered: ack.Rendered, LeaseEpoch: ack.LeaseEpoch, Status: ack.Status}, err
			},
		},
		identity: Identity{DeviceID: "pc-test"},
	}}
	frame := Frame{
		Method: httpMethodPost, Endpoint: "task-context", Actor: "owner-a",
		ConnectorSessionID: "session-hash", BoundDevice: "pc-test",
		Payload: map[string]any{
			"operation": "set", "task_id": "task-a", "revision": float64(1),
			"display_title": "Updating Cloudflare DNS",
		},
	}
	got := s.applyTaskContext(t.Context(), frame)
	structured, _ := got["structuredContent"].(map[string]any)
	if structured["status"] != "stored" || structured["revision"] != uint64(1) {
		t.Fatalf("unexpected task-context response: %#v", got)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "Updating Cloudflare DNS") {
		t.Fatalf("task title leaked into durable-style response: %s", raw)
	}
}

func TestSpec009TaskContextTransportRequiresGatewayBinding(t *testing.T) {
	called := false
	s := &session{runner: &Runner{
		config: Config{ApplyTaskContext: func(context.Context, TaskContextUpdate) (TaskContextAck, error) {
			called = true
			return TaskContextAck{}, nil
		}},
		identity: Identity{DeviceID: "pc-test"},
	}}
	got := s.applyTaskContext(t.Context(), Frame{
		Method: httpMethodPost, Endpoint: "task-context", Actor: "owner-a",
		Payload: map[string]any{"operation": "set", "task_id": "task-a", "revision": float64(1), "display_title": "Safe title"},
	})
	if called {
		t.Fatal("task-context callback ran without Gateway-authored session binding")
	}
	raw, _ := json.Marshal(got)
	if !strings.Contains(string(raw), "TASK_CONTEXT_INVALID") {
		t.Fatalf("missing binding did not return typed error: %s", raw)
	}
}

const httpMethodPost = "POST"
