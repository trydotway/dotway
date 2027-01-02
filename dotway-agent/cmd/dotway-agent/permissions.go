package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/cliruntime"
	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/ospermissions"
	"dotway.dev/agent/internal/remote"
	platformservice "dotway.dev/agent/internal/service"
)

// nativePermissions answers for the running Agent, see ospermissions.
type nativePermissions struct{}

func (nativePermissions) Probe(ctx context.Context) (computer.SystemPermissions, error) {
	return computer.ProbeSystemPermissions(ctx)
}
func (nativePermissions) Held() (computer.SystemPermissions, error) {
	return computer.HeldSystemPermissions()
}
func (nativePermissions) Request(ctx context.Context, p computer.SystemPermission) (bool, error) {
	return computer.RequestSystemPermission(ctx, p)
}
func (nativePermissions) Open(ctx context.Context, p computer.SystemPermission) error {
	return computer.OpenSystemPermission(ctx, p)
}
func (nativePermissions) Ask(ctx context.Context, title string, vietnamese *atomic.Bool, prompt *computer.PromptDecision) (computer.OwnQuestion, error) {
	return computer.AskOwnQuestion(ctx, title, vietnamese, prompt)
}

// Restart replaces the running Agent. Only the person's own press leads here.
func (nativePermissions) Restart() error { return platformservice.Start() }

// reopenAgent answers when macOS or a person opens Dotway Agent like an App.
// "Quit & Reopen" in System Settings does that after a new permission. The
// registered Agent starts again with it. Nothing else may start here: without
// arguments this program would open its local tool server.
func reopenAgent() {
	path, err := os.Executable()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	registration, err := platformservice.CurrentRegistration(ctx)
	if err != nil || !mayReopen(registration, path) {
		return
	}
	if err = platformservice.Start(); err != nil {
		log.Printf("reopen Dotway Agent: %v", err)
	}
}

func mayReopen(registration platformservice.Registration, program string) bool {
	if !registration.Installed || registration.BinaryPath != program {
		return false
	}
	wanted, err := remote.ConnectionWanted(registration.StateDir)
	return err == nil && wanted
}

// The CLI also owns a launchd service on Macs without the App. Neither
// a foreground CLI, a terminal probe nor an arbitrary copy may prompt.
func registeredCLI(ctx context.Context, stateDir string) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	path, err := os.Executable()
	if err != nil {
		return false
	}
	store, err := cliruntime.Open()
	if err != nil || !store.Owns(path) {
		return false
	}
	registration, err := platformservice.CurrentRegistration(ctx)
	return err == nil && registration.StateDir == stateDir && mayReopen(registration, path)
}

// followSystemPermissions runs beside the managed background connection.
func followSystemPermissions(ctx context.Context, stateDir string) (onReady func(*atomic.Bool), leave func()) {
	if !computer.SystemPermissionsManaged() && !registeredCLI(ctx, stateDir) {
		return nil, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	manager := ospermissions.New(stateDir, buildinfo.Version, nativePermissions{}, log.Printf)
	done := make(chan struct{})
	go func() {
		defer close(done)
		manager.Run(ctx)
	}()
	return manager.Connected, func() {
		cancel()
		<-done
	}
}

type permissionView struct {
	// System is empty on macOS and "gnome" where the Agent itself asks.
	System string `json:"system,omitempty"`
	// InputScope is omitted until the running Agent confirms the grant.
	InputScope computer.ControlScope `json:"input_scope,omitempty"`
	// Current is false when no running Agent confirmed the state lately.
	Current bool `json:"current"`
	// Attention: something is missing or waits for a restart of the Agent.
	Attention bool                 `json:"attention"`
	Items     []ospermissions.Item `json:"items"`
}

// Avoid accepting a grant from the prior process for up to 90 seconds
// after a restart. Only match launchd's exact pid field, never a substring.
func permissionProcessMatches(service platformservice.Status, pid int) bool {
	if !service.Running {
		return false
	}
	if service.Manager != "launchd" {
		return true
	}
	if pid <= 0 {
		return false
	}
	for _, line := range strings.Split(service.Detail, "\n") {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), " = "); ok && key == "pid" {
			return value == strconv.Itoa(pid)
		}
	}
	return false
}

func permissionDocument(stateDir string, service platformservice.Status) (permissionView, bool) {
	state, err := ospermissions.Read(stateDir)
	if err != nil {
		return permissionView{}, false
	}
	age := time.Since(state.UpdatedAt)
	// An Agent in a terminal is no service. Where it writes the state itself it
	// takes the time away when it ends.
	running := state.System != "" || permissionProcessMatches(service, state.ProbePID)
	view := permissionView{System: state.System, Items: state.Items, Current: running && age > -time.Minute && age < ospermissions.Fresh}
	for _, item := range state.Items {
		if view.Current && item.ID == computer.PermissionAccessibility {
			switch {
			case !item.Granted:
				view.InputScope = computer.ControlNone
			case item.RestartRequired: // the running process has a different grant
			case item.Limited:
				view.InputScope = computer.ControlChosenApps
			default:
				view.InputScope = computer.ControlAllApps
			}
		}
		// GNOME input is optional. The App only warns about a missing screen
		// grant or an actual restart requirement.
		optional := state.System == ospermissions.SystemGNOME && item.ID == computer.PermissionRemoteInput
		missing := !optional && !item.Granted && item.Pending == "" && item.Blocked == ""
		view.Attention = view.Attention || missing || item.RestartRequired
	}
	return view, true
}

func permissionsCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("permissions action is required: status, open or forget")
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		_, err := os.Stdout.WriteString("dotway permissions status [--watch] [--state-dir DIR]\ndotway permissions open|forget [--state-dir DIR] PERMISSION\n")
		return err
	}
	set := flag.NewFlagSet("permissions "+args[0], flag.ContinueOnError)
	stateDirFlag := set.String("state-dir", "", "Dotway state directory")
	watch := set.Bool("watch", false, "ask the running Agent to look often for a few seconds")
	tail := args[1:]
	// Accept the documented "open PERMISSION --state-dir PATH" as well
	// as the existing App's "open --state-dir PATH PERMISSION".
	if args[0] != "status" && len(tail) > 1 && !strings.HasPrefix(tail[0], "-") {
		tail = append(append([]string{}, tail[1:]...), tail[0])
	}
	if err := set.Parse(tail); err != nil {
		return err
	}
	stateDir, err := remote.ResolveStateDir(*stateDirFlag)
	if err != nil {
		return err
	}
	switch args[0] {
	case "status":
		if set.NArg() != 0 {
			return errors.New("unexpected permissions status argument")
		}
		if *watch {
			_ = ospermissions.Watch(stateDir)
		}
		service, serviceErr := currentServiceStatus()
		if serviceErr != nil {
			service.Running = false
		}
		view, ok := permissionDocument(stateDir, service)
		if !ok {
			view.Items = []ospermissions.Item{}
		}
		return json.NewEncoder(os.Stdout).Encode(view)
	case "open":
		if set.NArg() != 1 || *watch {
			return errors.New("name one permission: screen_recording, accessibility or remote_input")
		}
		err := ospermissions.Ask(context.Background(), stateDir, computer.SystemPermission(set.Arg(0)))
		var refused *ospermissions.RequestError
		if errors.As(err, &refused) { // the App says it in the person's language
			return json.NewEncoder(os.Stdout).Encode(map[string]string{"refused": refused.Code})
		}
		return err
	case "forget":
		if set.NArg() != 1 || *watch {
			return errors.New("name exactly one permission to forget")
		}
		switch computer.SystemPermission(set.Arg(0)) {
		case computer.PermissionScreenRecording:
			return forgetScreenPermission(context.Background(), stateDir)
		case computer.PermissionRemoteInput:
			return forgetInputPermission(context.Background(), stateDir)
		}
		return errors.New("only screen_recording and remote_input can be given back here")
	default:
		return errors.New("unknown permissions action (use status, open or forget)")
	}
}
