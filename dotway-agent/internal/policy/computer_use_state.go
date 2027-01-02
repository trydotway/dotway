package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const computerUseStateSchema = 1

// ComputerUseState is the device-local mirror of the owner-controlled
// Computer Use state. Revision is a UTC Unix-nanosecond Lamport value shared
// with the Gateway. A local stop may advance it while offline.
type ComputerUseState struct {
	Schema     int        `json:"schema"`
	Enabled    bool       `json:"enabled"`
	Revision   int64      `json:"revision"`
	Source     string     `json:"source"`
	UpdatedAt  time.Time  `json:"updated_at"`
	LastSyncAt *time.Time `json:"last_sync_at,omitempty"`
	SyncStatus string     `json:"sync_status,omitempty"`
}

func computerUseStatePath() string {
	return filepath.Join(filepath.Dir(defaultConfigPath()), "computer-use-state.json")
}

// PrivateStatePath names a file next to the Computer Use state, in the
// directory that belongs to the local user alone.
func PrivateStatePath(name string) string {
	return filepath.Join(filepath.Dir(defaultConfigPath()), name)
}

func ReadComputerUseState() (ComputerUseState, bool, error) {
	return readComputerUseStateAt(computerUseStatePath())
}

func readComputerUseStateAt(path string) (ComputerUseState, bool, error) {
	var state ComputerUseState
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return state, false, nil
	}
	if err != nil {
		return state, false, err
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return ComputerUseState{}, false, fmt.Errorf("invalid Computer Use state: %w", err)
	}
	if state.Schema != computerUseStateSchema || state.Revision <= 0 || state.UpdatedAt.IsZero() {
		return ComputerUseState{}, false, errors.New("invalid Computer Use state metadata")
	}
	state.Source = strings.TrimSpace(state.Source)
	if !validComputerUseSource(state.Source) {
		return ComputerUseState{}, false, errors.New("invalid Computer Use state source")
	}
	state.SyncStatus = strings.TrimSpace(state.SyncStatus)
	if state.SyncStatus == "" {
		if state.Source == "portal" {
			state.SyncStatus = "synced"
		} else {
			state.SyncStatus = "pending"
		}
	}
	if state.SyncStatus != "pending" && state.SyncStatus != "synced" {
		return ComputerUseState{}, false, errors.New("invalid Computer Use sync status")
	}
	return state, true, nil
}

func validComputerUseSource(source string) bool {
	switch source {
	case "portal", "app", "local_stop", "migration":
		return true
	default:
		return false
	}
}

func writeComputerUseStateAt(path string, state ComputerUseState) error {
	if state.Schema == 0 {
		state.Schema = computerUseStateSchema
	}
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".computer-use-state-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// ComputerUseEnabled returns the effective local state. Before the new state
// file exists, preserve the legacy fail-safe local-block behavior so upgrades
// do not silently widen or revoke an existing device. Once an explicit state
// file exists, corrupt/unreadable state fails closed.
func ComputerUseEnabled() bool {
	manager, managerErr := Global()
	legacyEnabled := managerErr == nil && !manager.Config().ComputerUseBlocked
	return computerUseEnabledAt(computerUseStatePath(), legacyEnabled)
}

func computerUseEnabledAt(path string, legacyEnabled bool) bool {
	state, ok, err := readComputerUseStateAt(path)
	if err != nil {
		return false
	}
	if ok {
		return state.Enabled
	}
	return legacyEnabled
}

func nextComputerUseRevision(current int64, now time.Time) int64 {
	revision := now.UTC().UnixNano()
	if revision <= current {
		revision = current + 1
	}
	return revision
}

// SetLocalComputerUseState records an explicit local owner action. local_stop
// can only disable. App may enable or disable and is synchronized by the
// authenticated Agent transport.
func SetLocalComputerUseState(enabled bool, source string) (ComputerUseState, error) {
	return setLocalComputerUseStateAt(computerUseStatePath(), enabled, source, time.Now().UTC())
}

func setLocalComputerUseStateAt(path string, enabled bool, source string, now time.Time) (ComputerUseState, error) {
	if source != "app" && source != "local_stop" {
		return ComputerUseState{}, errors.New("local Computer Use source must be app or local_stop")
	}
	if source == "local_stop" && enabled {
		return ComputerUseState{}, errors.New("local stop cannot enable Computer Use")
	}
	current, ok, err := readComputerUseStateAt(path)
	if err != nil {
		return ComputerUseState{}, err
	}
	var revision int64
	if ok {
		revision = current.Revision
	}
	now = now.UTC()
	next := nextComputerUseRevision(revision, now)
	state := ComputerUseState{
		Schema: computerUseStateSchema, Enabled: enabled,
		Revision: next, Source: source, UpdatedAt: time.Unix(0, next).UTC(), SyncStatus: "pending",
	}
	if err := writeComputerUseStateAt(path, state); err != nil {
		return ComputerUseState{}, err
	}
	return state, nil
}

// ApplyRemoteComputerUseState applies a newer Gateway state. A same-revision
// local stop wins deterministically; an older remote state can never re-enable
// a device that was stopped while offline.
func ApplyRemoteComputerUseState(in ComputerUseState) (ComputerUseState, bool, error) {
	legacyBlocked := false
	if manager, managerErr := Global(); managerErr == nil {
		legacyBlocked = manager.Config().ComputerUseBlocked
	}
	return applyRemoteComputerUseStateAt(computerUseStatePath(), in, legacyBlocked, time.Now().UTC())
}

func applyRemoteComputerUseStateAt(path string, in ComputerUseState, legacyBlocked bool, now time.Time) (ComputerUseState, bool, error) {
	if in.Schema == 0 {
		in.Schema = computerUseStateSchema
	}
	if in.Schema != computerUseStateSchema || in.Revision <= 0 || in.UpdatedAt.IsZero() ||
		!validComputerUseSource(in.Source) {
		return ComputerUseState{}, false, errors.New("invalid remote Computer Use state")
	}
	now = now.UTC()
	in.SyncStatus = "synced"
	in.LastSyncAt = &now
	if in.UpdatedAt.After(now.Add(5 * time.Minute)) {
		return ComputerUseState{}, false, errors.New("remote Computer Use state is from the future")
	}
	current, ok, err := readComputerUseStateAt(path)
	if err != nil {
		return ComputerUseState{}, false, err
	}
	if !ok {
		if legacyBlocked {
			current = ComputerUseState{
				Schema: computerUseStateSchema, Enabled: false,
				Revision: nextComputerUseRevision(in.Revision, now), Source: "migration", UpdatedAt: now, SyncStatus: "pending",
			}
			if err := writeComputerUseStateAt(path, current); err != nil {
				return ComputerUseState{}, false, err
			}
			return current, true, nil
		}
		if err := writeComputerUseStateAt(path, in); err != nil {
			return ComputerUseState{}, false, err
		}
		return in, true, nil
	}
	// A Local Stop committed while disconnected is a causal fence, not merely
	// a wall-clock timestamp. Until the Gateway echoes a local_stop revision,
	// a remote enable cannot erase that pending fence even if another host's
	// clock produced a numerically larger timestamp. After the stop is synced,
	// a later explicit owner Portal/App enable may advance the state normally.
	if current.Source == "local_stop" && current.SyncStatus == "pending" && !current.Enabled && in.Enabled && in.Source != "local_stop" {
		return current, false, nil
	}
	if in.Revision < current.Revision {
		return current, false, nil
	}
	if in.Revision == current.Revision {
		if current.Source == "local_stop" && in.Source != "local_stop" {
			return current, false, nil
		}
		if current.Enabled == in.Enabled && current.Source == in.Source {
			if current.SyncStatus != "synced" || current.LastSyncAt == nil {
				if err := writeComputerUseStateAt(path, in); err != nil {
					return ComputerUseState{}, false, err
				}
				return in, true, nil
			}
			return current, false, nil
		}
	}
	if err := writeComputerUseStateAt(path, in); err != nil {
		return ComputerUseState{}, false, err
	}
	return in, true, nil
}
