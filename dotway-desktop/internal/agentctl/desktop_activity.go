package agentctl

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

type DesktopActivityPage struct {
	LastAgentMode string            `json:"last_agent_mode"`
	Records       []DesktopActivity `json:"records"`
}

type DesktopActivity struct {
	At         time.Time `json:"at"`
	Action     string    `json:"action"`
	Phase      string    `json:"phase"`
	Scope      string    `json:"scope"`
	Mode       string    `json:"scope_mode"`
	Dispatched bool      `json:"effect_dispatched"`
}

func (c *Controller) DesktopActivity(ctx context.Context) (DesktopActivityPage, error) {
	raw, err := c.command(ctx, "activity", "--desktop-json", "--limit", "24")
	if err != nil {
		return DesktopActivityPage{}, err
	}
	var page DesktopActivityPage
	if err := json.Unmarshal(raw, &page); err != nil || page.Records == nil || len(page.Records) > 24 {
		return DesktopActivityPage{}, errors.New("invalid Core Computer Use activity response")
	}
	return page, nil
}

func (a DesktopActivity) Timestamp() string {
	return a.At.UTC().Format("2006-01-02 15:04:05.000Z")
}

func (a DesktopActivity) Label() string {
	switch a.Phase {
	case "verified":
		return "Completed"
	case "dispatched":
		return "Dispatched"
	case "dispatched_focus_moved":
		return "Dispatched, focus moved"
	case "settled":
		return "Settled"
	case "verify_failed":
		return "Verification failed"
	case "outcome_unknown":
		return "Outcome unknown"
	case "blocked_before_send":
		return "Blocked before dispatch"
	case "skipped":
		return "Skipped"
	default:
		return "Recorded"
	}
}

func DesktopScopeModeLabel(mode string) string {
	switch mode {
	case "enforced":
		return "Scope enforcement on"
	case "legacy_opt_in":
		return "Legacy opt-out for v1 and direct tools. Contract v2 remains scoped."
	case "disabled":
		return "Computer Use disabled"
	default:
		return "Agent mode unavailable"
	}
}
