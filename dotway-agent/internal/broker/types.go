package broker

type ExecutionContext struct {
	CorrelationID  string `json:"correlation_id,omitempty"`
	JobID          string `json:"job_id,omitempty"`
	Actor          string `json:"actor,omitempty"`
	DeviceID       string `json:"device_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type RunRequest struct {
	Capability string           `json:"capability"`
	Command   string           `json:"command"`
	Shell     string           `json:"shell,omitempty"`
	CWD       string           `json:"cwd,omitempty"`
	TimeoutMS int              `json:"timeout_ms,omitempty"`
	Context   ExecutionContext `json:"context,omitempty"`
}

type RunResult struct {
	ExitCode           *int             `json:"exit_code"`
	Signal             *string          `json:"signal"`
	TimedOut           bool             `json:"timed_out"`
	Truncated          bool             `json:"truncated"`
	Stdout             string           `json:"stdout"`
	Stderr             string           `json:"stderr"`
	StdoutBytes        int              `json:"stdout_bytes"`
	StderrBytes        int              `json:"stderr_bytes"`
	Context            ExecutionContext `json:"context"`
	RestrictionProfile *string          `json:"restriction_profile"`
}
