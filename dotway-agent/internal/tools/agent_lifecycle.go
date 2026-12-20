package tools

import (
	"context"
	"errors"

	"dotway.dev/agent/internal/engine"
)

// AgentDisconnect prepares the local Agent state for an intentional remote
// disconnect. It MUST preserve enrollment/device identity and MUST NOT shut
// down or reboot the operating system.
type AgentDisconnect func(context.Context) error

func RegisterAgentLifecycle(r *engine.Registry, disconnect AgentDisconnect) error {
	if r == nil || disconnect == nil {
		return errors.New("Agent lifecycle control is unavailable")
	}
	return r.Register("shutdown", func(ctx context.Context, _ map[string]any) (any, error) {
		if err := disconnect(ctx); err != nil {
			return nil, err
		}
		result := map[string]any{
			"content": []map[string]any{{
				"type": "text",
				"text": "Dotway remote Agent is disconnecting. The operating system remains running; enrollment and device identity are preserved.",
			}},
			"structuredContent": map[string]any{
				"status":                    "disconnecting",
				"effect_dispatched":         true,
				"remote_access_stopping":    true,
				"operating_system_shutdown": false,
				"enrollment_preserved":      true,
				"device_identity_preserved": true,
				"retryable":                 false,
			},
		}
		return engine.WithPostResponseAction(result, engine.PostResponseDisconnectSession), nil
	})
}
