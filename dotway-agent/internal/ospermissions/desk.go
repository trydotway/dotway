package ospermissions

import (
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"time"

	"dotway.dev/agent/internal/computer"
)

// SystemGNOME is a desktop where the screen share dialog of GNOME gives the
// permission. There is no list that a program could open or read, so the Agent
// asks on its badge and knows itself what GNOME remembers.
const SystemGNOME = "gnome"

const actionForget = "forget"

// Desk is the side of the running Agent there. It writes the same state for the
// App and the command line as Manager does on macOS, and takes the same
// requests of the person. It decides nothing.
type Desk struct {
	dir string

	mu    sync.Mutex
	state State
	saved time.Time
}

func NewDesk(stateDir, system, version string) *Desk {
	d := &Desk{dir: stateDir, state: State{
		Schema: 1, System: system, AgentVersion: version, Items: []Item{{ID: computer.PermissionScreenRecording}},
	}}
	if previous, err := Read(stateDir); err == nil && previous.System == system {
		d.state.Guide, d.state.LastRequest = previous.Guide, previous.LastRequest
	}
	return d
}

// Publish stores the present state when it changed, and often enough to show
// that the Agent still runs.
func (d *Desk) Publish(items ...Item) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if reflect.DeepEqual(d.state.Items, items) && time.Since(d.saved) < heartbeat {
		return nil
	}
	return d.write(items)
}

// write needs the lock.
func (d *Desk) write(items []Item) error {
	d.state.Items = items
	d.state.UpdatedAt = time.Now().UTC()
	if err := writeJSON(filepath.Join(d.dir, stateFile), d.state); err != nil {
		return err
	}
	d.saved = time.Now()
	return nil
}

// Next returns a request that has no answer yet. One that waited too long is
// left alone: the person has gone on to something else.
func (d *Desk) Next() (id string, permission computer.SystemPermission, forget, ok bool) {
	var r request
	if readJSON(filepath.Join(d.dir, requestFile), &r) != nil || r.Schema != 1 || len(r.ID) != 16 {
		return "", "", false, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state.item(r.Permission) == nil {
		return "", "", false, false
	}
	if age := time.Since(r.At); r.ID == d.state.LastRequest || age < -time.Minute || age > requestLimit {
		return "", "", false, false
	}
	return r.ID, r.Permission, r.Action == actionForget, true
}

// Answer ends a request. code is empty, or says why nothing was done.
func (d *Desk) Answer(id, code string, items ...Item) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.state.LastRequest, d.state.LastError = id, code
	return d.write(items)
}

// Guided reports whether the person was already asked once about all of these on
// this profile.
func (d *Desk) Guided(permissions ...computer.SystemPermission) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state.Guide.FinishedAt.IsZero() {
		return false
	}
	asked := d.state.Guide.Asked
	if len(asked) == 0 {
		asked = []computer.SystemPermission{computer.PermissionScreenRecording}
	}
	for _, id := range permissions {
		if !slices.Contains(asked, id) {
			return false
		}
	}
	return true
}

func (d *Desk) GuideDone(items ...Item) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.state.Guide.FinishedAt, d.state.Guide.Asked = time.Now().UTC(), nil
	for _, item := range items {
		d.state.Guide.Asked = append(d.state.Guide.Asked, item.ID)
	}
	return d.write(items)
}

// Leave says that no Agent stands behind the state anymore.
func (d *Desk) Leave() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.state.UpdatedAt = time.Time{}
	_ = writeJSON(filepath.Join(d.dir, stateFile), d.state)
}
