// Package onlineupdate is the side of the running Agent in an online update
// (Spec 023). It knows the newest release that the Gateway offers and starts the
// installing process when the owner agreed: in the Portal, on the badge of this
// computer, or with the command that an AI ran for them. What is installed and
// how it is proven is the work of package updateflow, the same for all three.
package onlineupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/cliruntime"
	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/policy"
	"dotway.dev/agent/internal/remote"
	"dotway.dev/agent/internal/tools"
	"dotway.dev/agent/internal/updateflow"
)

var _ remote.Updates = (*Manager)(nil)

// Manager lives as long as the Agent.
type Manager struct {
	store           cliruntime.Store
	device, gateway string
	version         string
	log             func(string, ...any)
	times           timing

	// Replaceable in tests.
	launch  func(updateflow.Record) error
	running func() int
	idle    func() time.Duration
	ask     func(context.Context, string, *atomic.Bool, *computer.PromptDecision) (computer.OwnQuestion, error)

	starting sync.Mutex
	mu       sync.Mutex
	offer    remote.UpdateOffer
	language *atomic.Bool
	changed  chan struct{} // closed and replaced when something above changes
}

type timing struct {
	watch, rest time.Duration // how often the journal is read during an update, and otherwise
	settle      time.Duration // between connected and the first question
	quiet       time.Duration // how long no AI agent used the screen before a question
	look        time.Duration // how often to look whether the question may come now
	question    time.Duration // how long a question stays
	later       time.Duration // after "Not now"
	ignored     time.Duration // after a question that nobody answered
	retry       time.Duration // where no question can be shown now
	news        time.Duration // how long the card about the result stays
}

var normal = timing{
	watch: 400 * time.Millisecond, rest: 2 * time.Second,
	settle: 15 * time.Second, quiet: 45 * time.Second, look: 5 * time.Second,
	question: 5*time.Minute - time.Second, later: 24 * time.Hour, ignored: 4 * time.Hour, retry: 10 * time.Minute,
	news: 12 * time.Second,
}

// New returns nil where online updates are off or somebody else installs this
// Agent. The Portal then tells the owner how to update instead.
func New(ctx context.Context, device, gateway string, log func(string, ...any)) *Manager {
	if !updateflow.Enabled() {
		return nil
	}
	store, err := cliruntime.Open()
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err = updateflow.Managed(ctx, store); err != nil {
		log("online updates unavailable: %v", err)
		return nil
	}
	return newManager(store, device, gateway, buildinfo.Version, log)
}

func newManager(store cliruntime.Store, device, gateway, version string, log func(string, ...any)) *Manager {
	return &Manager{
		store: store, device: device, gateway: gateway, version: version, log: log, times: normal,
		launch: updateflow.Start, running: tools.RunningCommands, idle: tools.DesktopIdle, ask: computer.AskOwnQuestion,
		changed: make(chan struct{}),
	}
}

// Command names this program and the shell that commands of an AI run in, so
// that the Gateway can write the exact official command for this computer.
func (m *Manager) Command() (program, shell string) {
	program, err := os.Executable()
	if err != nil {
		return "", ""
	}
	if manager, err := policy.Global(); err == nil {
		shell, _ = manager.SnapshotMap()["defaultShell"].(string)
	}
	shell = strings.ToLower(filepath.Base(strings.ReplaceAll(shell, `\`, "/")))
	return program, strings.TrimSuffix(shell, ".exe")
}

func (m *Manager) announce() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.change()
}

// change needs the lock.
func (m *Manager) change() {
	close(m.changed)
	m.changed = make(chan struct{})
}

// Connected is called on every connection, with the badge language of the owner.
func (m *Manager) Connected(vietnamese *atomic.Bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	first := m.language == nil
	if m.language = vietnamese; first {
		m.change()
	}
}

// Offer keeps the newest release that the Gateway found. Anything that is not
// newer than this Agent takes the offer away.
func (m *Manager) Offer(o remote.UpdateOffer) {
	if !updateflow.ValidTarget(m.version, o.Version, o.Integrity) || !updateflow.ValidTarget(m.version, o.Version, o.PlatformIntegrity) {
		o = remote.UpdateOffer{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if o != m.offer {
		m.offer = o
		m.change()
	}
}

func stateOf(r updateflow.Record) remote.UpdateState {
	return remote.UpdateState{ID: r.ID, Source: r.Source, From: r.Previous, To: r.Target, State: r.State, Code: r.Code, UpdatedAt: r.Updated}
}

func (m *Manager) latest() (updateflow.Record, bool) {
	r, ok := updateflow.Latest(m.store, m.device, m.gateway)
	if ok {
		r = updateflow.Settled(m.store, r)
	}
	return r, ok
}

// Start begins an update that the owner agreed to.
func (m *Manager) Start(_ context.Context, in remote.UpdateRequest) (remote.UpdateState, error) {
	m.starting.Lock()
	defer m.starting.Unlock()
	if _, err := updateflow.Read(m.store, in.ID); err != nil && !in.Interrupt {
		if n := m.running(); n > 0 {
			return remote.UpdateState{}, &remote.UpdateRefusal{Code: "UPDATE_DEVICE_BUSY", Message: "commands still run on this computer and would be stopped", Running: n}
		}
	}
	r, err := updateflow.Begin(m.store, updateflow.Record{
		ID: in.ID, Device: m.device, Gateway: m.gateway, Source: in.Source,
		Previous: m.version, Target: in.Version, Integrity: in.Integrity, PlatformIntegrity: in.PlatformIntegrity,
	}, m.launch)
	switch {
	case errors.Is(err, updateflow.ErrRunning):
		return stateOf(r), &remote.UpdateRefusal{Code: "UPDATE_RUNNING", Message: err.Error()}
	case errors.Is(err, updateflow.ErrNotNewer):
		return remote.UpdateState{}, &remote.UpdateRefusal{Code: "UPDATE_NOT_NEWER", Message: err.Error()}
	case errors.Is(err, updateflow.ErrInvalid):
		return remote.UpdateState{}, &remote.UpdateRefusal{Code: "UPDATE_INVALID", Message: err.Error()}
	case err != nil:
		return remote.UpdateState{}, err
	}
	m.log("update=%s source=%s to=%s state=%s", r.ID, r.Source, r.Target, r.State)
	m.announce()
	return stateOf(r), nil
}

// Follow reports the newest update while this connection lives. An old one is
// no news: the Gateway heard of it, or it does not matter any more.
func (m *Manager) Follow(ctx context.Context, send func(remote.UpdateState) error) error {
	var told remote.UpdateState
	for {
		wait := m.times.rest
		if r, ok := m.latest(); ok {
			final := updateflow.Final(r.State)
			if !final {
				wait = m.times.watch
			}
			if state := stateOf(r); state != told && (!final || time.Since(r.Updated) < 24*time.Hour) {
				if err := send(state); err != nil {
					return err
				}
				told = state
			}
		}
		if !m.pause(ctx, wait) {
			return nil
		}
	}
}

// pause ends early when something changed.
func (m *Manager) pause(ctx context.Context, d time.Duration) bool {
	m.mu.Lock()
	changed := m.changed
	m.mu.Unlock()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-changed:
	case <-timer.C:
	}
	return true
}

// Run serves the command line and the badge of this computer until the Agent
// ends.
func (m *Manager) Run(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.takeRequests(ctx)
	}()
	defer func() { <-done }()
	for ready := false; !ready; {
		m.mu.Lock()
		ready = m.language != nil
		m.mu.Unlock()
		if !ready && !m.pause(ctx, time.Minute) {
			return
		}
	}
	m.tellResult(ctx)
	if !sleep(ctx, m.times.settle) {
		return
	}
	for m.pause(ctx, m.round(ctx)) {
	}
}

// takeRequests answers "dotway update --apply".
func (m *Manager) takeRequests(ctx context.Context) {
	for sleep(ctx, m.times.watch) {
		if r, ok := updateflow.TakeRequest(m.store); ok {
			_, err := m.Start(ctx, remote.UpdateRequest{
				ID: r.ID, Source: updateflow.SourceChat, Interrupt: true, // the command itself runs here
				UpdateOffer: remote.UpdateOffer{Version: r.Version, Integrity: r.Integrity, PlatformIntegrity: r.PlatformIntegrity},
			})
			if err != nil {
				m.log("update from the command line: %v", err)
			}
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
