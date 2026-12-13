package policy

import (
	"encoding/hex"
	"time"
)

const DesktopActionEvent = "desktop.action"
const DesktopModeEvent = "desktop.scope_mode"

var desktopActionKinds = codeSet("open", "activate", "key", "click", "type", "move", "scroll",
	"drag", "wait_for", "observe", "verify", "invoke")
var desktopActionPhases = codeSet("dispatched", "dispatched_focus_moved", "settled", "verified",
	"verify_failed", "outcome_unknown", "blocked_before_send", "skipped", "completed")
var desktopScopeModes = codeSet("enforced", "legacy_opt_in", "disabled")

type DesktopActivity struct {
	LastAgentMode string          `json:"last_agent_mode,omitempty"`
	Records       []DesktopAction `json:"records"`
}

// DesktopAction carries only closed action/phase codes and a shortened opaque
// scope reference. It never includes action arguments, titles or image data.
type DesktopAction struct {
	At         time.Time `json:"at"`
	Action     string    `json:"action"`
	Phase      string    `json:"phase"`
	Scope      string    `json:"scope,omitempty"`
	Mode       string    `json:"scope_mode"`
	Dispatched bool      `json:"effect_dispatched"`
}

func (m *Manager) AuditDesktopAction(action, phase, scopeID, mode string, dispatched bool, at time.Time) {
	if !desktopActionKinds[action] || !desktopActionPhases[phase] || !desktopScopeModes[mode] {
		return
	}
	details := map[string]any{"action": action, "scope_mode": mode, "effect_dispatched": dispatched}
	if !at.IsZero() {
		details["finished_at"] = at.UTC().Format(time.RFC3339Nano)
	}
	if len(scopeID) == 32 {
		if _, err := hex.DecodeString(scopeID); err == nil {
			details["scope"] = scopeID[:8]
		}
	}
	m.Audit(DesktopActionEvent, phase, details)
}

func ReadDesktopActivity(path string, query ActivityQuery) (DesktopActivity, error) {
	out := DesktopActivity{Records: []DesktopAction{}}
	query.Event = DesktopActionEvent
	page, err := ReadActivity(path, query)
	if err != nil {
		return out, err
	}
	for _, record := range page.Records {
		action, _ := record.Details["action"].(string)
		mode, _ := record.Details["scope_mode"].(string)
		if !desktopActionKinds[action] || !desktopActionPhases[record.Outcome] || !desktopScopeModes[mode] {
			continue
		}
		scope, _ := record.Details["scope"].(string)
		if _, err := hex.DecodeString(scope); len(scope) != 8 || err != nil {
			scope = ""
		}
		effect, _ := record.Details["effect_dispatched"].(bool)
		finished, _ := record.Details["finished_at"].(string)
		at, err := time.Parse(time.RFC3339Nano, finished)
		if err != nil {
			at = record.At
		}
		out.Records = append(out.Records, DesktopAction{at.UTC().Truncate(time.Millisecond),
			action, record.Outcome, scope, mode, effect})
	}
	mode, err := ReadActivity(path, ActivityQuery{Limit: 1, Event: DesktopModeEvent})
	if err != nil {
		return out, err
	}
	if len(mode.Records) == 1 {
		value, _ := mode.Records[0].Details["scope_mode"].(string)
		if desktopScopeModes[value] {
			out.LastAgentMode = value
		}
	}
	return out, nil
}
