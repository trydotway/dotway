// Package control is the one place that decides how this computer connects to
// Dotway: sign in, install the runtime, register it, start it and prove that
// it is connected. The command line uses it directly and the App can drive it
// through "dotway up --json" (Spec 013).
package control

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"dotway.dev/agent/internal/remote"
	"dotway.dev/agent/internal/service"
)

// Result codes, see specs/013-dotway-cli-core/contracts/cli.md.
const (
	CodeInterrupted        = "interrupted"
	CodeBusy               = "busy"
	CodeSignInFailed       = "sign_in_failed"
	CodeSignInTimeout      = "sign_in_timeout"
	CodeServiceUnavailable = "service_unavailable"
	CodeStartFailed        = "start_failed"
	CodeConnectTimeout     = "connect_timeout"
	CodeRejected           = "rejected"
	CodePlanLimit          = "plan_limit" // approved, but the plan does not cover this computer
	CodeManagedElsewhere   = "managed_elsewhere"
	CodeFailed             = "failed"
)

// Error is a failure with a stable code for scripts and the App.
type Error struct {
	Code string
	Err  error
	// Restored reports that the previous runtime was put back.
	Restored bool
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

func fail(code string, err error) *Error {
	if errors.Is(err, context.Canceled) {
		code = CodeInterrupted
	}
	return &Error{Code: code, Err: err}
}

// Step ids and states of the progress stream.
const (
	StepSignIn   = "sign_in"
	StepRuntime  = "runtime"
	StepRegister = "register"
	StepStart    = "start"
	StepConnect  = "connect"
	StepStop     = "stop"
	StepRestore  = "restore"

	Running = "running"
	Done    = "done"
	Failed  = "failed"
)

// Reporter receives progress. Calls come from one goroutine.
type Reporter interface {
	Step(id, state string)
	Verification(code, url string)
}

// Owner says who registered the background Agent.
type Owner string

const (
	OwnerNone  Owner = "none"
	OwnerCLI   Owner = "cli"
	OwnerOther Owner = "app" // the Dotway App or a manual registration
)

// Profile is the device profile a command works on.
type Profile struct {
	StateDir   string
	Server     string
	BinaryPath string // registered binary, empty when nothing is registered
	Owner      Owner
}

func (p Profile) Registered() bool { return p.BinaryPath != "" }

// Backend is the operating system and Gateway side, replaceable in tests.
type Backend interface {
	Registration(context.Context) (service.Registration, error)
	ServiceStatus() (service.Status, error)
	InstallService(service.Config) error
	StartService() error
	StopService() error
	SignIn(ctx context.Context, profile Profile, pending func(code, url string)) error
}

// Runtimes is the part of cliruntime.Store used here.
type Runtimes interface {
	Install(ctx context.Context, version string) (string, error)
	Owns(path string) bool
	Prune(keep ...string)
}

type Controller struct {
	Backend  Backend
	Runtimes Runtimes
	Version  string
	Report   Reporter

	ConnectTimeout time.Duration
	StartGrace     time.Duration
	Poll           time.Duration
}

func (c *Controller) defaults() {
	if c.ConnectTimeout <= 0 {
		c.ConnectTimeout = 45 * time.Second
	}
	if c.StartGrace <= 0 {
		c.StartGrace = 8 * time.Second
	}
	if c.Poll <= 0 {
		c.Poll = 300 * time.Millisecond
	}
}

func (c *Controller) step(id, state string) {
	if c.Report != nil {
		c.Report.Step(id, state)
	}
}

// Profile resolves what a command works on: explicit flags first, then the
// registered background profile, then the defaults.
func (c *Controller) Profile(ctx context.Context, stateDir, server string) (Profile, error) {
	registration, err := c.Backend.Registration(ctx)
	profile := Profile{StateDir: stateDir, Server: server, Owner: OwnerNone}
	if err == nil && registration.Installed {
		profile.BinaryPath = registration.BinaryPath
		profile.Owner = OwnerOther
		if c.Runtimes.Owns(registration.BinaryPath) {
			profile.Owner = OwnerCLI
		}
		if profile.StateDir == "" {
			profile.StateDir = registration.StateDir
		}
		if profile.Server == "" && samePath(profile.StateDir, registration.StateDir) {
			profile.Server = registration.ServerURL
		}
		if !samePath(profile.StateDir, registration.StateDir) {
			// Another profile holds the only registration of this user.
			err = &Error{Code: CodeManagedElsewhere, Err: errors.New("the background Agent of this user belongs to another Dotway profile")}
		}
	}
	resolved, resolveErr := remote.ResolveStateDir(profile.StateDir)
	if resolveErr != nil {
		return profile, resolveErr
	}
	profile.StateDir = resolved
	if pairing, pairingErr := remote.LoadPairing(profile.StateDir); pairingErr == nil {
		if profile.Server == "" {
			profile.Server = pairing.Server
		} else if err == nil && !sameOrigin(profile.Server, pairing.Server) {
			err = &Error{Code: CodeManagedElsewhere, Err: fmt.Errorf("this computer is signed in to %s; run dotway logout before using %s", pairing.Server, profile.Server)}
		}
	}
	if profile.Server == "" {
		profile.Server = remote.DefaultGateway
	}
	return profile, err
}

func sameOrigin(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(a), "/"), strings.TrimSuffix(strings.TrimSpace(b), "/"))
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// State is what is known locally about the connection.
type State struct {
	Enrolled  bool
	DeviceID  string
	Gateway   string
	Wanted    bool
	Lifecycle remote.Lifecycle
	Service   service.Status
	// Agent is the one that works with this profile now, if the system tells.
	// It can also run in a terminal.
	Agent   service.AgentProcess
	Working bool
	// ServiceErr is set when the service manager could not be asked.
	ServiceErr error
}

func (c *Controller) State(stateDir string) State {
	state := State{Wanted: true}
	if wanted, err := remote.ConnectionWanted(stateDir); err == nil {
		state.Wanted = wanted
	}
	if pairing, err := remote.LoadPairing(stateDir); err == nil {
		state.DeviceID, state.Gateway = pairing.DeviceID, pairing.Server
		state.Enrolled = pairing.ApprovalStatus == "" || pairing.ApprovalStatus == "approved"
	}
	if lifecycle, err := remote.ReadLifecycle(stateDir); err == nil {
		state.Lifecycle = lifecycle
	}
	state.Service, state.ServiceErr = c.Backend.ServiceStatus()
	state.Agent, state.Working = workingAgent(stateDir)
	return state
}

// Replaceable in tests.
var (
	workingAgent = service.WorkingAgent
	endAgent     = service.EndAgent
	outdated     = service.Outdated
)

// Running says that an Agent works, in the background or in a terminal.
func (s State) Running() bool { return s.Service.Running || s.Working }

// InTerminal says that the Agent that works is not the background one.
func (s State) InTerminal() bool { return s.Working && !s.Agent.Background }

// Connected requires a running Agent, not only the last state some earlier
// process wrote.
func (s State) Connected() bool {
	return s.Enrolled && s.Running() && s.Lifecycle.State == "ready"
}

func (s State) NeedsSignIn() bool {
	return !s.Enrolled || rejected(s.Lifecycle.State)
}

func rejected(lifecycle string) bool {
	switch lifecycle {
	case "logged_out", "not_enrolled", "auth_required", "revoked":
		return true
	}
	return false
}

// Suspended: the plan of the account does not cover this computer. It stays
// approved, and the Agent connects by itself once it is covered again.
func (s State) Suspended() bool {
	return s.Enrolled && s.Lifecycle.State == "suspended"
}

type UpOptions struct {
	Repair   bool // register and restart even when everything looks right
	TakeOver bool // move an Agent registered by the App to the CLI
	Keep     bool // use the registered runtime, because it is newer than this one
}

type UpResult struct {
	Already    bool // nothing had to change
	Updated    bool // the registered runtime was replaced
	SignedIn   bool
	BinaryPath string
}

// Up takes the profile to Connected. It is safe to run at any time.
func (c *Controller) Up(ctx context.Context, profile Profile, options UpOptions) (UpResult, error) {
	c.defaults()
	result := UpResult{BinaryPath: profile.BinaryPath}
	before := c.State(profile.StateDir)
	if before.ServiceErr != nil {
		return result, fail(CodeServiceUnavailable, before.ServiceErr)
	}
	wasConnected := before.Connected()

	target := profile.BinaryPath
	if (profile.Owner != OwnerOther || options.TakeOver) && !options.Keep {
		c.step(StepRuntime, Running)
		installed, err := c.Runtimes.Install(ctx, c.Version)
		if err != nil {
			c.step(StepRuntime, Failed)
			return result, fail(CodeFailed, err)
		}
		target = installed
		c.step(StepRuntime, Done)
	}
	result.BinaryPath = target
	replace := profile.Registered() && !samePath(profile.BinaryPath, target)
	// A newer Dotway that keeps its place knows better how it is registered.
	stale := profile.Registered() && !options.Keep &&
		outdated(service.Config{BinaryPath: target, StateDir: profile.StateDir, ServerURL: profile.Server})
	register := !profile.Registered() || replace || stale || !before.Service.Installed || !before.Service.Enabled || options.Repair

	if wasConnected && !register && !before.InTerminal() {
		result.Already = true
		return result, nil
	}
	if before.NeedsSignIn() {
		if err := c.signIn(ctx, profile); err != nil {
			return result, err
		}
		result.SignedIn = true
	}
	if err := ctx.Err(); err != nil {
		return result, fail(CodeInterrupted, err)
	}

	if before.InTerminal() {
		// Two Agents would push each other off the Gateway. The person asks for
		// the background one now.
		c.step(StepStop, Running)
		if err := endAgent(ctx, profile.StateDir); err != nil {
			c.step(StepStop, Failed)
			return result, fail(CodeStartFailed, err)
		}
		c.step(StepStop, Done)
	}

	// A paused Agent asks once a minute. Whoever runs this command may just have
	// restored the computer in the Portal, so it asks now.
	restart := replace || stale || options.Repair || before.Suspended() || before.InTerminal()
	since, err := c.activate(profile, target, register, restart, before.Service.Running)
	if err == nil {
		err = c.waitConnected(ctx, profile, since)
		// The Gateway can have forgotten this device since it was approved.
		if code := codeOf(err); code == CodeRejected && !result.SignedIn {
			if err = c.signIn(ctx, profile); err == nil {
				result.SignedIn = true
				if since, err = c.activate(profile, target, false, true, true); err == nil {
					err = c.waitConnected(ctx, profile, since)
				}
			}
		}
	}
	if err != nil {
		if replace && wasConnected && codeOf(err) != CodeInterrupted {
			return result, c.restore(ctx, profile, err)
		}
		return result, err
	}
	result.Updated = replace
	c.Runtimes.Prune(target, profile.BinaryPath)
	return result, nil
}

func codeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func (c *Controller) signIn(ctx context.Context, profile Profile) error {
	c.step(StepSignIn, Running)
	err := c.Backend.SignIn(ctx, profile, func(code, url string) {
		if c.Report != nil {
			c.Report.Verification(code, url)
		}
	})
	if err != nil {
		c.step(StepSignIn, Failed)
		if errors.Is(err, remote.ErrSuspended) {
			return fail(CodePlanLimit, err)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return fail(CodeSignInTimeout, errors.New("the sign-in was not approved in time"))
		}
		return fail(CodeSignInFailed, err)
	}
	c.step(StepSignIn, Done)
	return nil
}

// SignIn approves the device without starting anything.
func (c *Controller) SignIn(ctx context.Context, profile Profile) error {
	return c.signIn(ctx, profile)
}

// activate registers and starts the Agent. It takes no context on purpose:
// once the old Agent is stopped the new one must be started, also when the
// user presses Ctrl+C in between.
func (c *Controller) activate(profile Profile, binary string, register, restart, running bool) (time.Time, error) {
	if restart && running {
		c.step(StepStop, Running)
		if err := c.Backend.StopService(); err != nil {
			c.step(StepStop, Failed)
			return time.Time{}, fail(CodeStartFailed, err)
		}
		c.step(StepStop, Done)
		running = false
	}
	if err := os.MkdirAll(profile.StateDir, 0o700); err != nil {
		return time.Time{}, fail(CodeFailed, err)
	}
	// launchd starts the Agent while registering it, so the intent must be on
	// disk before.
	if err := remote.WriteConnectionIntent(profile.StateDir, "connected"); err != nil {
		return time.Time{}, fail(CodeFailed, err)
	}
	var since time.Time
	if !running {
		since = time.Now().UTC()
		if err := remote.WriteLifecycle(profile.StateDir, "connecting", map[string]any{"reason": "agent_starting"}); err != nil {
			return since, fail(CodeFailed, err)
		}
	}
	if register {
		c.step(StepRegister, Running)
		if err := c.Backend.InstallService(service.Config{BinaryPath: binary, StateDir: profile.StateDir, ServerURL: profile.Server}); err != nil {
			c.step(StepRegister, Failed)
			return since, fail(CodeServiceUnavailable, err)
		}
		c.step(StepRegister, Done)
	}
	c.step(StepStart, Running)
	if err := c.Backend.StartService(); err != nil {
		c.step(StepStart, Failed)
		return since, fail(CodeStartFailed, err)
	}
	c.step(StepStart, Done)
	return since, nil
}

// waitConnected ignores any state written before since, because that belongs
// to an earlier Agent process.
func (c *Controller) waitConnected(ctx context.Context, profile Profile, since time.Time) error {
	c.step(StepConnect, Running)
	err := c.pollConnected(ctx, profile, since)
	if err != nil {
		c.step(StepConnect, Failed)
		return err
	}
	c.step(StepConnect, Done)
	return nil
}

func (c *Controller) pollConnected(parent context.Context, profile Profile, since time.Time) error {
	ctx, cancel := context.WithTimeout(parent, c.ConnectTimeout)
	defer cancel()
	ticker := time.NewTicker(c.Poll)
	defer ticker.Stop()
	started := time.Now()
	last := remote.Lifecycle{}
	for {
		state := c.State(profile.StateDir)
		if state.Lifecycle.UpdatedAt.After(since) {
			last = state.Lifecycle
			if state.Connected() {
				return nil
			}
			if state.Suspended() {
				return fail(CodePlanLimit, remote.ErrSuspended)
			}
			if rejected(last.State) {
				return fail(CodeRejected, errors.New("the Gateway asks this device to sign in again"))
			}
		}
		if state.ServiceErr == nil && !state.Service.Running && time.Since(started) > c.StartGrace {
			return fail(CodeStartFailed, errors.New("the background Agent stopped right after it started"+reason(last)))
		}
		select {
		case <-ctx.Done():
			if parent.Err() != nil {
				return fail(CodeInterrupted, parent.Err())
			}
			return fail(CodeConnectTimeout, fmt.Errorf("the Agent runs but did not reach the Gateway within %s%s", c.ConnectTimeout, reason(last)))
		case <-ticker.C:
		}
	}
}

func reason(lifecycle remote.Lifecycle) string {
	text := lifecycle.State
	if detail, ok := lifecycle.Details["reason"].(string); ok && detail != "" {
		text += ", " + detail
	}
	if text == "" {
		return ""
	}
	return " (" + text + ")"
}

// restore puts the former registration back after a failed replacement.
func (c *Controller) restore(ctx context.Context, former Profile, cause error) error {
	c.step(StepRestore, Running)
	_ = c.Backend.StopService()
	since, err := c.activate(former, former.BinaryPath, true, false, false)
	if err == nil {
		err = c.pollConnected(context.WithoutCancel(ctx), former, since)
	}
	failure := &Error{Code: codeOf(cause), Err: cause}
	if failure.Code == "" {
		failure.Code = CodeFailed
	}
	if err != nil {
		c.step(StepRestore, Failed)
		failure.Err = fmt.Errorf("%w; the previous version could not be started again either: %v", cause, err)
		return failure
	}
	c.step(StepRestore, Done)
	failure.Restored = true
	return failure
}

// Down stops the Agent and keeps it off after the next login. The enrolment
// stays.
func (c *Controller) Down(profile Profile) error {
	c.step(StepStop, Running)
	err := remote.WriteConnectionIntent(profile.StateDir, "stopped")
	if err == nil {
		err = c.Backend.StopService()
	}
	if err == nil {
		err = endAgent(context.Background(), profile.StateDir) // one in a terminal
	}
	if err == nil {
		err = remote.WriteLifecycle(profile.StateDir, "stopped", map[string]any{"reason": "explicit_stop"})
	}
	if err != nil {
		c.step(StepStop, Failed)
		return fail(CodeFailed, err)
	}
	c.step(StepStop, Done)
	return nil
}
