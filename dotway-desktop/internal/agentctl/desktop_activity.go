package agentctl

// DesktopActivity is one row of the Computer Use activity.
type DesktopActivity struct{ Phase string }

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
