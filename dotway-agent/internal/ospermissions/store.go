// Package ospermissions leads the person through the permissions that the
// operating system gives to the background Agent, one after the other, and
// keeps their real state for the App and the command line.
//
// Two small files in the state directory connect the Agent with the other
// programs. The Agent alone writes the state, because the operating system
// answers for the program that asks. The others only leave a request.
package ospermissions

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"dotway.dev/agent/internal/computer"
)

const (
	stateFile   = "os-permissions.json"
	requestFile = "os-permissions-request.json"
	watchFile   = "os-permissions-watch"

	fileLimit = 16 << 10

	// Fresh is how long a state counts as the present one. The Agent writes it
	// at least every heartbeat.
	Fresh     = 90 * time.Second
	heartbeat = 30 * time.Second

	watchFor = 8 * time.Second

	// requestLimit is how long a request of the person waits for a Desk.
	requestLimit = 10 * time.Second
)

// Order is the stable on-disk and CLI order, independent of onboarding.
var Order = []computer.SystemPermission{computer.PermissionScreenRecording, computer.PermissionAccessibility}

// Item is one permission. Granted is the answer of the operating system.
type Item struct {
	ID      computer.SystemPermission `json:"id"`
	Granted bool                      `json:"granted"`
	// Limited: granted, but only for the apps that the person chose.
	Limited bool `json:"limited,omitempty"`
	// Setting is the page of System Settings on this Mac, when it has several
	// names. It decides which steps Dotway shows.
	Setting computer.ControlSetting `json:"setting,omitempty"`
	// RestartRequired: granted, but the running Agent still has the old answer.
	RestartRequired bool `json:"restart_required"`
	// Opened and Skipped are what the person pressed, never a permission.
	Opened  bool `json:"opened,omitempty"`
	Skipped bool `json:"skipped,omitempty"`

	// Only from a Desk. Pending is "badge" or "system_dialog" while the person
	// is asked, Last how a request ended without a permission, Blocked why
	// nothing can be asked now.
	Pending string    `json:"pending,omitempty"`
	Since   time.Time `json:"since,omitzero"`
	Last    string    `json:"last,omitempty"`
	Blocked string    `json:"blocked,omitempty"`
	// Devices is what the person allowed of PermissionRemoteInput: "mouse",
	// "keyboard". Clipboard: also text through the clipboard.
	Devices   []string `json:"devices,omitempty"`
	Clipboard bool     `json:"clipboard,omitempty"`
	// Together: one dialog gave this and the other permission, so taking this one
	// back takes both.
	Together bool `json:"together,omitempty"`
}

// Guide is the one tour after the first connection. It is finished when the person
// has answered.
type Guide struct {
	// Claim the initial OS request before opening Settings. A restart or a
	// later revocation must never turn into another automatic request.
	ControlRequested bool      `json:"control_requested,omitempty"`
	StartedAt        time.Time `json:"started_at,omitzero"`
	FinishedAt       time.Time `json:"finished_at,omitzero"`
	// Asked is what a Desk has asked about by then. In an older state it was the screen.
	Asked []computer.SystemPermission `json:"asked,omitempty"`
}

type State struct {
	Schema       int       `json:"schema"`
	UpdatedAt    time.Time `json:"updated_at"`
	ProbePID     int       `json:"probe_pid,omitempty"`
	AgentVersion string    `json:"agent_version,omitempty"`
	Items        []Item    `json:"items"`
	Guide        Guide     `json:"guide"`
	LastRequest  string    `json:"last_request,omitempty"`

	// Only from a Desk. LastError is why the last request led to nothing.
	System    string `json:"system,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

func (s *State) item(id computer.SystemPermission) *Item {
	for i := range s.Items {
		if s.Items[i].ID == id {
			return &s.Items[i]
		}
	}
	return nil
}

type request struct {
	Schema     int                       `json:"schema"`
	ID         string                    `json:"id"`
	Permission computer.SystemPermission `json:"permission"`
	At         time.Time                 `json:"at"`
	Action     string                    `json:"action,omitempty"` // empty asks for the permission
}

func known(id computer.SystemPermission) bool {
	return slices.Contains(Order, id) || slices.Contains(gnomeOrder, id)
}

// gnomeOrder is the order there. An Agent that offers no input leaves the
// second one out.
var gnomeOrder = []computer.SystemPermission{computer.PermissionScreenRecording, computer.PermissionRemoteInput}

func readJSON(path string, value any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > fileLimit {
		return errors.New("unexpected Dotway permission file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, value)
}

func writeJSON(path string, value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(append(raw, '\n'))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// Read returns the last state that the Agent wrote.
func Read(stateDir string) (State, error) {
	var state State
	if err := readJSON(filepath.Join(stateDir, stateFile), &state); err != nil {
		return State{}, err
	}
	order := Order
	switch state.System {
	case "":
	case SystemGNOME:
		order = gnomeOrder[:max(1, min(len(state.Items), len(gnomeOrder)))]
	default:
		order = nil
	}
	if state.Schema != 1 || len(order) == 0 || len(state.Items) != len(order) {
		return State{}, errors.New("unsupported Dotway permission state")
	}
	for i, item := range state.Items {
		if item.ID != order[i] {
			return State{}, errors.New("unsupported Dotway permission state")
		}
	}
	return state, nil
}
