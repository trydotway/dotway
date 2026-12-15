package agentctl

import (
	"context"
	"encoding/json"
	"errors"
)

type ScopeApp struct {
	WindowID      string `json:"window_id"`
	Name          string `json:"name"`
	PreferenceKey string `json:"preference_key,omitempty"`
	Approved      bool   `json:"approved"`
}

func (c *Controller) ComputerScope(ctx context.Context, action, windowID string) ([]ScopeApp, error) {
	args := append(c.baseArgs("computer-use"), "scope-"+action)
	if windowID != "" {
		args = append(args, windowID)
	}
	raw, err := c.command(ctx, args...)
	if err != nil {
		return nil, err
	}
	var response struct {
		Apps  []ScopeApp `json:"apps"`
		Error string     `json:"error"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, errors.New("invalid Computer Use scope response")
	}
	if response.Error != "" {
		return nil, errors.New(response.Error)
	}
	return response.Apps, nil
}
