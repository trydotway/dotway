package remote

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// GrantOnlineUpdate is the Gateway's word that the owner of this device agreed
// to this update. Which version may run is checked here again.
const GrantOnlineUpdate = "online_update"

func decodePayload(payload map[string]any, out any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (s *session) startUpdate(ctx context.Context, frame Frame) map[string]any {
	var request UpdateRequest
	if decodePayload(frame.Payload, &request) != nil {
		return toolError("UPDATE_INVALID", "the update request is invalid")
	}
	state, err := s.runner.config.Updates.Start(ctx, request)
	var refusal *UpdateRefusal
	if errors.As(err, &refusal) {
		out := toolError(refusal.Code, refusal.Message)
		if refusal.Running > 0 {
			out["structuredContent"].(map[string]any)["running"] = refusal.Running
		}
		return out
	}
	if err != nil {
		return toolError("UPDATE_FAILED", "the update could not be started")
	}
	return map[string]any{"structuredContent": updatePayload(state)}
}

func updatePayload(state UpdateState) map[string]any {
	raw, _ := json.Marshal(state)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

// followUpdates tells the Gateway how to update this computer from its command
// line, and how an update goes. The Agent that comes back
// after the restart reports the end of it.
func (s *session) followUpdates(ctx context.Context) {
	program, shell := s.runner.config.Updates.Command()
	send, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := s.send(send, Frame{Type: "update_ready", Payload: map[string]any{"program": program, "shell": shell}})
	cancel()
	if err != nil {
		return
	}
	err = s.runner.config.Updates.Follow(ctx, func(state UpdateState) error {
		send, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return s.send(send, Frame{Type: "update_state", Payload: updatePayload(state)})
	})
	if err != nil && ctx.Err() == nil && s.runner.config.Logger != nil {
		s.runner.config.Logger.Print("the state of an update could not be sent")
	}
}
