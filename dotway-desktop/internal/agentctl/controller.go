package agentctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	AgentPath string
	StateDir  string
	ServerURL string
}

type ServiceStatus struct {
	Installed bool   `json:"installed"`
	Enabled   bool   `json:"enabled"`
	Running   bool   `json:"running"`
	Manager   string `json:"manager"`
	Detail    string `json:"detail,omitempty"`
}

// AgentProcess is the Agent that works with this profile now, wherever it was
// started. Only Linux tells.
type AgentProcess struct {
	PID        int  `json:"pid,omitempty"`
	Background bool `json:"background"`
}

type Lifecycle struct {
	State     string         `json:"state"`
	UpdatedAt time.Time      `json:"updated_at,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
}

type Status struct {
	Enrolled         bool          `json:"enrolled"`
	Gateway          string        `json:"gateway,omitempty"`
	ConnectionWanted *bool         `json:"connection_wanted,omitempty"`
	AgentRunning     bool          `json:"-"`
	Lifecycle        Lifecycle     `json:"lifecycle,omitempty"`
	Service          ServiceStatus `json:"service,omitempty"`
	Agent            *AgentProcess `json:"agent,omitempty"`
	Version          string        `json:"version,omitempty"`    // of the core this App brings
	ManagedBy        string        `json:"managed_by,omitempty"` // "cli", "app" or "none"
	RegisteredAgent  string        `json:"registered_agent,omitempty"`
	Permissions      *Permissions  `json:"permissions,omitempty"` // only where the system gives them to the Agent
	ownAgent         string        // the program this App brings
}

// RunningVersion is what the connected Agent reported about itself.
func (s Status) RunningVersion() string {
	version, _ := s.Lifecycle.Details["agent_version"].(string)
	return version
}

// InTerminal says that the person runs the Agent in a terminal. It is as good a
// connection as the background one, and the App leaves it alone until the person
// asks for something else.
func (s Status) InTerminal() bool { return s.Agent != nil && !s.Agent.Background }

// NeedsCore says that the Agent is not the one the core would run: an App of
// an earlier version registered its own, or another version runs. The core
// decides which version is newer and never goes back.
func (s Status) NeedsCore() bool {
	if s.InTerminal() {
		return false
	}
	if InPlace {
		return s.otherAppAgent()
	}
	running := s.RunningVersion()
	return s.ManagedBy == "app" || running != "" && s.Version != "" && running != s.Version
}

// otherAppAgent says that macOS starts the Agent of another copy of the App, or
// one from where an earlier version of this App kept it. macOS gives its
// permissions to one exact program, so the App runs the one it brings.
func (s Status) otherAppAgent() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	return otherAgent(s.ManagedBy, s.RegisteredAgent, s.ownAgent)
}

func otherAgent(managedBy, registered, own string) bool {
	return managedBy == "app" && registered != "" && own != "" && filepath.Clean(registered) != filepath.Clean(own)
}

// AgentPID returns the PID reported by the managed Agent service. The Desktop
// uses this only for the Windows foreground-permission handoff immediately
// after a successful Computer Use enable/restart. An absent, stopped or
// malformed service detail never falls back to process-name discovery.
func (s Status) AgentPID() (int, bool) {
	if !s.Service.Running {
		return 0, false
	}
	for _, field := range strings.Fields(s.Service.Detail) {
		if !strings.HasPrefix(field, "pid=") {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimPrefix(field, "pid="))
		return pid, err == nil && pid > 0
	}
	return 0, false
}

// PausedByPlan is the state of an approved computer that the plan of the account
// does not cover. The Agent keeps asking and connects by itself.
const (
	PausedByPlan = "Paused by your plan"
	pausedDetail = "Free covers one computer. In the Portal under Plan & Billing, upgrade if needed and press Restore. This computer then connects by itself."
)

const terminalDetail = "Agent runs in a terminal and is connected. It stops when that terminal closes."

func (s Status) Presentation() (string, string) {
	// Durable authorization errors survive a missing/invalid pairing cache.
	switch s.Lifecycle.State {
	case "auth_required":
		return "Sign in required", "Connect again to verify this device with Dotway."
	case "revoked":
		return "Revoked", "This device is revoked and must be enrolled again."
	}
	if !s.Enrolled {
		if s.Lifecycle.State == "logged_out" {
			return "Stopped", "Profile is logged out. Connect to enroll this device again."
		}
		return "Not enrolled", "Verify this device from the Dotway Portal."
	}
	running := s.AgentRunning || s.Service.Running
	switch s.Lifecycle.State {
	case "suspended":
		return PausedByPlan, pausedDetail
	case "ready":
		if s.InTerminal() {
			return "Connected", terminalDetail
		}
		if running {
			return "Connected", "Agent is running and connected to the Gateway."
		}
		return "Offline", "Device is enrolled, but the Agent is not running."
	case "reconnecting":
		if running {
			return "Reconnecting", "The running Agent is reconnecting to the Gateway."
		}
		return "Offline", "Device is enrolled, but the Agent is not running."
	case "connecting":
		if running {
			return "Connecting", "The Agent is establishing its authenticated Gateway session."
		}
		return "Offline", "Device is enrolled, but the Agent is not running."
	case "initializing_tools":
		if running {
			return "Connecting", "The Agent is authenticated and waiting for routed MCP tools proof."
		}
		return "Offline", "Device is enrolled, but the Agent is not running."
	case "enrolled_offline", "offline":
		if running {
			return "Connecting", "The Agent is running and waiting for a Gateway connection."
		}
		return "Offline", "Device is enrolled, but the Agent is not running."
	case "stopped":
		return "Stopped", "The Agent was explicitly stopped."
	case "auth_required", "not_enrolled":
		return "Sign in required", "Connect again to verify this device with Dotway."
	case "logged_out":
		return "Stopped", "Profile is logged out. Connect to enroll this device again."
	case "revoked":
		return "Revoked", "This device is revoked and must be enrolled again."
	case "failed", "degraded":
		return "Needs attention", "The Agent reported a degraded state."
	default:
		if running {
			return "Connecting", "The Agent is running and its connection state is not ready yet."
		}
		return "Offline", "Device is enrolled, but the Agent is not running."
	}
}

func (s Status) NeedsEnrollment() bool {
	if !s.Enrolled {
		return true
	}
	switch s.Lifecycle.State {
	case "logged_out", "not_enrolled", "auth_required", "revoked":
		return true
	default:
		return false
	}
}

func (s Status) SwitchOn() bool {
	if !s.Enrolled {
		return false
	}
	switch s.Lifecycle.State {
	case "logged_out", "not_enrolled", "auth_required", "revoked", "failed":
		return false
	case "stopped":
		return s.ConnectionWanted != nil && *s.ConnectionWanted
	default:
		if s.ConnectionWanted != nil {
			return *s.ConnectionWanted
		}
		return s.AgentRunning || s.Service.Running
	}
}

func (s Status) Connected() bool {
	return s.Enrolled && s.Lifecycle.State == "ready" && (s.AgentRunning || s.Service.Running)
}

// ActionErrorMessage says what a person can do about a failure.
func ActionErrorMessage(err error) string {
	var core *CoreError
	if errors.As(err, &core) {
		switch core.Code {
		case "sign_in_timeout":
			return "The approval was not given in time. Turn the switch on to try again."
		case "sign_in_failed":
			return "The sign-in did not finish. Check the network and try again."
		case "rejected":
			return "This computer needs a new approval. Turn the switch on to sign in."
		case "connect_timeout":
			return "Dotway runs but cannot reach the Gateway. Check the network."
		case "plan_limit":
			return pausedDetail
		case "service_unavailable", "start_failed":
			return "The background Agent could not start. Open Diagnostics for the reason."
		case "busy":
			return "Another Dotway command is still running. Try again in a moment."
		case "managed_elsewhere":
			return "This computer is signed in to another Dotway server. Log out first."
		}
	}
	return "Agent action failed. Check Diagnostics or OS permissions."
}

type Controller struct{ cfg Config }

func New(cfg Config) (*Controller, error) {
	path := strings.TrimSpace(cfg.AgentPath)
	if path == "" {
		return nil, errors.New("Agent path is required")
	}
	if !filepath.IsAbs(path) {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		path = abs
	}
	cfg.AgentPath = path
	if cfg.StateDir != "" && !filepath.IsAbs(cfg.StateDir) {
		return nil, errors.New("state directory must be absolute")
	}
	return &Controller{cfg: cfg}, nil
}

func (c *Controller) baseArgs(command string) []string {
	args := []string{command}
	if c.cfg.StateDir != "" {
		args = append(args, "--state-dir", c.cfg.StateDir)
	}
	return args
}

func (c *Controller) command(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.cfg.AgentPath, args...)
	configureDesktopProcess(cmd)
	cmd.Env = os.Environ()
	var stdout boundedOutput
	cmd.Stdout = &stdout
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, errors.New("Dotway Agent command failed")
	}
	return stdout.buffer.Bytes(), nil
}

// Bound retained output even if a broken Core produces an unexpectedly large reply.
type boundedOutput struct {
	buffer bytes.Buffer
}

func (o *boundedOutput) Write(p []byte) (int, error) {
	const limit = 1 << 20
	if len(p) > limit-o.buffer.Len() {
		return 0, errors.New("Dotway Agent output exceeded its bound")
	}
	return o.buffer.Write(p)
}

func (c *Controller) Status(ctx context.Context) (Status, error) {
	raw, err := c.command(ctx, c.baseArgs("status")...)
	if err != nil {
		return Status{}, err
	}
	var result Status
	if err = json.Unmarshal(raw, &result); err != nil {
		return Status{}, errors.New("invalid Agent status response")
	}
	// The core names the Agent that holds this profile, or else the one of the
	// service manager. An executable-name match could instead be a
	// status/diagnostics command or another profile, not this connection.
	result.AgentRunning = result.Service.Running || result.Agent != nil
	result.ownAgent = c.cfg.AgentPath
	return result, nil
}

func (c *Controller) ComputerUseStatus(ctx context.Context) (bool, error) {
	raw, err := c.command(ctx, "computer-use", "status")
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(string(raw)) {
	case "enabled":
		return true, nil
	case "disabled":
		return false, nil
	default:
		return false, errors.New("invalid Computer Use status response")
	}
}

func (c *Controller) SetComputerUse(ctx context.Context, enabled bool) error {
	action := "app-disable"
	if enabled {
		action = "app-enable"
	}
	_, err := c.command(ctx, "computer-use", action)
	return err
}

func (c *Controller) LogoutProfile(ctx context.Context) error {
	args := c.baseArgs("logout")
	if c.cfg.ServerURL != "" {
		args = append(args, "--server", c.cfg.ServerURL)
	}
	_, err := c.command(ctx, args...)
	return err
}

func Timeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		d = 15 * time.Second
	}
	return context.WithTimeout(parent, d)
}
