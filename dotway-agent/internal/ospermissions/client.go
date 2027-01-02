package ospermissions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"time"

	"dotway.dev/agent/internal/computer"
)

// ErrAgentSilent means that no running Agent took the request.
var ErrAgentSilent = errors.New("the Dotway Agent did not answer; connect Dotway first")

// RequestError says why the running Agent did not do what the person asked.
type RequestError struct{ Code string }

func (e *RequestError) Error() string { return "the Dotway Agent did not ask: " + e.Code }

// Watch asks the Agent to look often for a few seconds, while somebody looks
// at the permissions.
func Watch(stateDir string) error {
	path := filepath.Join(stateDir, watchFile)
	now := time.Now()
	if err := os.Chtimes(path, now, now); err == nil {
		return nil
	}
	if _, err := os.Stat(stateDir); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o600)
}

// Ask leaves a request for the running Agent: put Dotway Agent into the list of
// the operating system and open that list. It waits until the Agent has it.
func Ask(ctx context.Context, stateDir string, permission computer.SystemPermission) error {
	return send(ctx, stateDir, permission, "")
}

// Forget asks the running Agent to give a permission back. Only a Desk can do
// that; macOS keeps its permissions itself.
func Forget(ctx context.Context, stateDir string, permission computer.SystemPermission) error {
	if state, err := Read(stateDir); err != nil {
		return ErrAgentSilent
	} else if state.System == "" {
		return errors.New("turn this permission off in the settings of the operating system")
	}
	return send(ctx, stateDir, permission, actionForget)
}

func send(ctx context.Context, stateDir string, permission computer.SystemPermission, action string) error {
	if !known(permission) {
		return errors.New("unknown permission")
	}
	if _, err := os.Stat(stateDir); err != nil {
		return ErrAgentSilent
	}
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	r := request{Schema: 1, ID: hex.EncodeToString(id[:]), Permission: permission, At: time.Now().UTC(), Action: action}
	if err := writeJSON(filepath.Join(stateDir, requestFile), r); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		if state, err := Read(stateDir); err == nil && state.LastRequest == r.ID {
			if state.LastError != "" {
				return &RequestError{state.LastError}
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ErrAgentSilent
		case <-time.After(100 * time.Millisecond):
		}
	}
}
