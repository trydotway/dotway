package policy

import "time"

// TaskContextEvent records that a task title left the Agent's memory. Only
// counters and a reason code are written, never the title or its task ID.
const TaskContextEvent = "task_context.retired"

var taskContextCounters = codeSet("accepted", "rejected", "rendered", "retired", "revision", "render_ms")

func (m *Manager) AuditTaskContextRetired(reason string, accepted, rejected, rendered, retired, revision uint64, render time.Duration) {
	m.Audit(TaskContextEvent, "success", map[string]any{
		"reason": exportCode(reason, exportReasons), "accepted": accepted, "rejected": rejected, "rendered": rendered,
		"retired": retired, "revision": revision, "render_ms": render.Milliseconds(),
	})
}
