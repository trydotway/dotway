package agentctl

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

type Lifecycle struct {
	State     string    `json:"state"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

type Status struct {
	Enrolled         bool          `json:"enrolled"`
	Gateway          string        `json:"gateway,omitempty"`
	ConnectionWanted *bool         `json:"connection_wanted,omitempty"`
	AgentRunning     bool          `json:"-"`
	Lifecycle        Lifecycle     `json:"lifecycle,omitempty"`
	Service          ServiceStatus `json:"service,omitempty"`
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
	case "ready":
		if running {
			return "Connected", "Agent is running and connected to the Gateway."
		}
		return "Offline", "Device is enrolled, but the Agent is not running."
	case "reconnecting":
		if running {
			return "Reconnecting", "The running Agent is reconnecting to the Gateway."
		}
		return "Offline", "Device is enrolled, but the Agent is not running."
	case "connecting", "initializing_tools":
		if running {
			return "Connecting", "The Agent is running and establishing its Gateway session."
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

var (
	ErrBackgroundAgentNotInstalled = errors.New("background Agent is not installed")
	errBackgroundStartAfterInstall = errors.New("background Agent registration installed, but start failed")
	errConnectionTimeout           = errors.New("Dotway Agent did not reach Connected state")
	errConnectionRejected          = errors.New("Dotway Agent requires a new enrollment")
)

func serviceActionPreflight(status Status) error {
	if strings.HasPrefix(status.Service.Manager, "windows-") && !status.Service.Installed {
		return ErrBackgroundAgentNotInstalled
	}
	return nil
}

func ActionErrorMessage(err error) string {
	if errors.Is(err, ErrBackgroundAgentNotInstalled) {
		return "Background Agent is not registered. Use Repair background integration, then connect again."
	}
	if errors.Is(err, errBackgroundStartAfterInstall) {
		return "Autostart registration was applied, but the Agent could not start. Check Diagnostics or OS permissions."
	}
	if errors.Is(err, errConnectionTimeout) {
		return "The Agent started but did not reach Connected state. Check the Gateway and Diagnostics."
	}
	if errors.Is(err, errConnectionRejected) {
		return "This profile is no longer authorized. Connect again and approve a new enrollment."
	}
	return "Agent action failed. Check Diagnostics or OS permissions."
}

type Controller struct {
	cfg       Config
	enrollMu  sync.Mutex
	enrolling bool
}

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
	// Desktop controls the registered background Agent. Core verifies the
	// manager-owned process; an executable-name match could instead be a
	// status/diagnostics command or another profile, not this connection.
	result.AgentRunning = result.Service.Running
	return result, nil
}

// Preserve a paired profile's origin when Desktop was launched without flags.
// Resolve per action from read-only Core status; never rewrite shared config or
// pairing, and never silently fall back to another Gateway after a probe error.
func (c *Controller) connectionServer(ctx context.Context) (string, error) {
	if c.cfg.ServerURL != "" {
		return c.cfg.ServerURL, nil
	}
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	status, err := c.Status(probe)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(status.Gateway), nil
}

func (c *Controller) serviceArgs(action string) []string {
	args := []string{"service", action}
	if c.cfg.StateDir != "" {
		args = append(args, "--state-dir", c.cfg.StateDir)
	}
	if c.cfg.ServerURL != "" && action == "install" {
		args = append(args, "--server", c.cfg.ServerURL)
	}
	return args
}

func (c *Controller) Start(ctx context.Context) error {
	if status, err := c.Status(ctx); err == nil {
		if err = serviceActionPreflight(status); err != nil {
			return err
		}
	}
	_, err := c.command(ctx, c.serviceArgs("start")...)
	return err
}

func (c *Controller) Stop(ctx context.Context) error {
	_, err := c.command(ctx, c.serviceArgs("stop")...)
	return err
}

func (c *Controller) RepairBackground(ctx context.Context) error {
	serverURL, err := c.connectionServer(ctx)
	if err != nil {
		return err
	}
	args := c.serviceArgs("install")
	if c.cfg.ServerURL == "" && serverURL != "" {
		args = append(args, "--server", serverURL)
	}
	if _, err := c.command(ctx, args...); err != nil {
		return err
	}
	if err := c.Start(ctx); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return errBackgroundStartAfterInstall
	}
	return nil
}

func (c *Controller) RemoveBackground(ctx context.Context) error {
	_, err := c.command(ctx, c.serviceArgs("uninstall")...)
	return err
}

func (c *Controller) Enroll(ctx context.Context, openVerification func(string) error) error {
	c.enrollMu.Lock()
	if c.enrolling {
		c.enrollMu.Unlock()
		return errors.New("enrollment is already in progress")
	}
	c.enrolling = true
	c.enrollMu.Unlock()
	defer func() {
		c.enrollMu.Lock()
		c.enrolling = false
		c.enrollMu.Unlock()
	}()

	serverURL, err := c.connectionServer(ctx)
	if err != nil {
		return err
	}
	args := []string{"enroll"}
	if c.cfg.StateDir != "" {
		args = append(args, "--state-dir", c.cfg.StateDir)
	}
	if serverURL != "" {
		args = append(args, "--server", serverURL)
	}
	args = append(args, "--approval-timeout", "10m")

	cmd := exec.CommandContext(ctx, c.cfg.AgentPath, args...)
	configureDesktopProcess(cmd)
	cmd.Env = os.Environ()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return errors.New("cannot start enrollment")
	}
	cmd.Stderr = io.Discard
	if err = cmd.Start(); err != nil {
		return errors.New("cannot start enrollment")
	}

	opened := false
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "Open: ") && !opened {
			opened = true
			if openVerification != nil {
				if openErr := openVerification(strings.TrimSpace(strings.TrimPrefix(line, "Open: "))); openErr != nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
					return errors.New("cannot open verification page")
				}
			}
		}
	}
	if err = scanner.Err(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return errors.New("enrollment output unavailable")
	}
	if err = cmd.Wait(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errors.New("enrollment approval timed out")
		}
		return errors.New("enrollment did not complete")
	}
	return nil
}

func (c *Controller) Connect(ctx context.Context, openVerification func(string) error) error {
	status, err := c.Status(ctx)
	if err != nil {
		return err
	}
	if status.Connected() {
		return nil
	}
	if status.NeedsEnrollment() {
		if err = c.Enroll(ctx, openVerification); err != nil {
			return err
		}
		status, err = c.Status(ctx)
		if err != nil {
			return err
		}
	}
	if !status.Service.Installed {
		if err = c.RepairBackground(ctx); err != nil {
			return err
		}
	} else if !status.SwitchOn() {
		if err = c.Start(ctx); err != nil {
			return err
		}
	}
	return c.waitForConnected(ctx)
}

func (c *Controller) waitForConnected(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		status, err := c.Status(ctx)
		if err == nil {
			if status.Connected() {
				return nil
			}
			switch status.Lifecycle.State {
			case "logged_out", "not_enrolled", "auth_required", "revoked":
				return errConnectionRejected
			case "failed", "degraded":
				return errors.New("Dotway Agent reported a degraded state")
			}
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return errConnectionTimeout
			}
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c *Controller) Disconnect(ctx context.Context) error {
	return c.Stop(ctx)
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
	action := "disable"
	if enabled {
		action = "enable"
	}
	if _, err := c.command(ctx, "computer-use", action); err != nil {
		return err
	}
	status, err := c.Status(ctx)
	if err != nil {
		return err
	}
	if status.AgentRunning || status.Service.Running {
		_, err = c.command(ctx, c.serviceArgs("restart")...)
	}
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
