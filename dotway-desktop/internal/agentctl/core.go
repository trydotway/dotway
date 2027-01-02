package agentctl

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync/atomic"
	"time"
)

// The App has no connection logic of its own. The core behind the "dotway"
// command signs in, installs, registers, starts and stops the Agent; the App
// asks for it and shows what the core reports (Spec 013).

// InPlace keeps the Agent inside the App. macOS grants screen and input access
// to that program, and a Store package may not install programs elsewhere.
// Everywhere else the core runs its own copy, the same for App and command.
var InPlace = inPlaceDefault

// CoreError is a failure the core explained with a code of its contract.
type CoreError struct {
	Code     string
	Restored bool
}

func (e *CoreError) Error() string { return "Dotway core: " + e.Code }

type coreEvent struct {
	Event    string `json:"event"`
	ID       string `json:"id"`
	State    string `json:"state"`
	OK       bool   `json:"ok"`
	Code     string `json:"code"`
	Restored bool   `json:"restored"`
}

// Up connects this computer, whatever that takes. signingIn tells when the
// core waits for the approval in the browser, which the core opens as well.
func (c *Controller) Up(ctx context.Context, signingIn func(bool)) (signedIn bool, err error) {
	args := []string{"up", "--json", "--open", "--yes"}
	args = append(args, ownership(InPlace, runtime.GOOS)...)
	err = c.core(ctx, args, func(event coreEvent) {
		if event.Event != "step" || event.ID != "sign_in" {
			return
		}
		signedIn = event.State == "done"
		if signingIn != nil {
			signingIn(event.State == "running")
		}
	})
	return signedIn, err
}

// ownership: on macOS an App also takes over from another copy of the App. The
// core still never goes back to an older version and never replaces the Agent
// of the command line with one from an App.
func ownership(inPlace bool, goos string) []string {
	switch {
	case !inPlace:
		return []string{"--take-over"}
	case goos == "darwin":
		return []string{"--in-place", "--take-over"}
	default:
		return []string{"--in-place"}
	}
}

// Down stops the Agent and keeps it off. The sign-in of this computer stays.
func (c *Controller) Down(ctx context.Context) error {
	return c.core(ctx, []string{"down", "--json"}, nil)
}

func (c *Controller) core(ctx context.Context, args []string, observe func(coreEvent)) error {
	if c.cfg.StateDir != "" {
		args = append(args, "--state-dir", c.cfg.StateDir)
	}
	if c.cfg.ServerURL != "" {
		args = append(args, "--server", c.cfg.ServerURL)
	}
	// While one Agent replaces another there is a moment without any. A stop
	// request waits for the end of that step.
	var replacing atomic.Bool
	cmd := exec.CommandContext(ctx, c.cfg.AgentPath, args...)
	cmd.Cancel = func() error {
		for deadline := time.Now().Add(10 * time.Second); replacing.Load() && time.Now().Before(deadline); {
			time.Sleep(50 * time.Millisecond)
		}
		return interruptCore(cmd.Process)
	}
	cmd.WaitDelay = 5 * time.Second
	configureDesktopProcess(cmd)
	cmd.Env = os.Environ()
	cmd.Stderr = io.Discard
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return errors.New("Dotway core could not start")
	}
	if err = cmd.Start(); err != nil {
		return errors.New("Dotway core could not start")
	}
	var result *coreEvent
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		var event coreEvent
		if json.Unmarshal(lines.Bytes(), &event) != nil {
			continue
		}
		if event.Event == "result" {
			result = &event
			continue
		}
		if event.Event == "step" {
			switch event.ID {
			case "stop", "register", "start", "restore":
				replacing.Store(event.State == "running")
			}
		}
		if observe != nil {
			observe(event)
		}
	}
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := cmd.Wait()
	switch {
	case result != nil && result.OK:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case result != nil:
		return &CoreError{Code: result.Code, Restored: result.Restored}
	case waitErr != nil:
		return errors.New("Dotway core stopped unexpectedly")
	}
	return errors.New("Dotway core gave no result")
}
