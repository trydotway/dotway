package agentctl

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ConnectionBackend is the serialized set of Core operations used by the
// desktop switch. One worker prevents an old install or enrollment from
// starting the Agent after a newer OFF or logout.
type ConnectionBackend interface {
	Status(context.Context) (Status, error)
	Start(context.Context) error
	RepairBackground(context.Context) error
	Disconnect(context.Context) error
	Enroll(context.Context, func(string) error) error
	LogoutProfile(context.Context) error
}

type ConnectionIntentState struct {
	Pending   bool
	Wanted    bool
	Enrolling bool
	Failure   string
}

type ConnectionResult struct {
	Wanted   bool
	Enrolled bool
	Logout   bool
	Err      error
}

type ConnectionManager struct {
	mu               sync.Mutex
	backend          ConnectionBackend
	openVerification func(string) error
	completed        func(ConnectionResult)
	wanted           bool
	pending          bool
	enrolling        bool
	worker           bool
	closed           bool
	workerDone       chan struct{}
	connecting       bool
	revision         uint64
	cancel           context.CancelFunc
	failure          string
	logoutRequested  bool
	logoutWaiters    []chan error
}

func NewConnectionManager(backend ConnectionBackend, open func(string) error, completed func(ConnectionResult)) *ConnectionManager {
	return &ConnectionManager{backend: backend, openVerification: open, completed: completed}
}

func (m *ConnectionManager) State() ConnectionIntentState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return ConnectionIntentState{Pending: m.pending, Wanted: m.wanted, Enrolling: m.enrolling, Failure: m.failure}
}

// Request records intent immediately. Callers can submit OFF while
// install, start, enrollment or the Gateway handshake is pending.
func (m *ConnectionManager) Request(wanted bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	if m.pending && m.wanted == wanted && !m.logoutRequested {
		return
	}
	m.wanted = wanted
	m.revision++
	m.pending = true
	m.failure = ""
	if !wanted && m.connecting && m.cancel != nil {
		m.cancel()
	}
	m.startWorker()
}

// Logout is a barrier and is never coalesced away by a later ON.
func (m *ConnectionManager) Logout(ctx context.Context) error {
	done := make(chan error, 1)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("Dotway is shutting down")
	}
	m.wanted = false
	m.revision++
	m.pending = true
	m.failure = ""
	m.logoutRequested = true
	m.logoutWaiters = append(m.logoutWaiters, done)
	if m.connecting && m.cancel != nil {
		m.cancel()
	}
	m.startWorker()
	m.mu.Unlock()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown owns only interactive work started by this desktop. It cancels and
// reaps a pending enrollment/start command while keeping an established Agent
// and its durable intent. Accepted OFF/logout work is allowed to finish.
func (m *ConnectionManager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	m.closed = true
	if m.connecting && m.cancel != nil {
		m.cancel()
	}
	done := m.workerDone
	m.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *ConnectionManager) startWorker() {
	if !m.worker {
		m.worker = true
		m.workerDone = make(chan struct{})
		go m.run(m.workerDone)
	}
}

func (m *ConnectionManager) run(done chan struct{}) {
	defer close(done)
	for {
		m.mu.Lock()
		revision, wanted, logout, closing := m.revision, m.wanted, m.logoutRequested, m.closed
		var waiters []chan error
		if logout {
			m.logoutRequested = false
			waiters = m.logoutWaiters
			m.logoutWaiters = nil
		}
		timeout := 30 * time.Second
		if wanted && !logout {
			timeout = 10*time.Minute + 45*time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		m.cancel = cancel
		m.connecting = wanted && !logout
		m.enrolling = false
		m.mu.Unlock()

		result := ConnectionResult{Wanted: wanted, Logout: logout}
		switch {
		case logout:
			result.Err = m.backend.LogoutProfile(ctx)
		case wanted && closing:
			result.Err = context.Canceled
		case wanted:
			result.Enrolled, result.Err = m.connect(ctx)
		default:
			result.Err = m.disconnect(ctx)
		}
		cancel()

		m.mu.Lock()
		m.cancel = nil
		m.connecting = false
		m.enrolling = false
		again := revision != m.revision || m.logoutRequested || (logout && wanted)
		closing = m.closed
		if !again {
			m.pending = false
			m.worker = false
			if result.Err != nil {
				m.failure = result.Message()
			}
		}
		m.mu.Unlock()
		for _, done := range waiters {
			done <- result.Err
		}
		// Superseded errors cannot replace a newer intent's UI.
		if !again && !closing && m.completed != nil {
			m.completed(result)
		}
		if !again {
			return
		}
	}
}

// Local status probes must not inherit enrollment's ten-minute budget.
func (m *ConnectionManager) status(ctx context.Context) (Status, error) {
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	return m.backend.Status(probe)
}

func (m *ConnectionManager) disconnect(ctx context.Context) error {
	status, err := m.status(ctx)
	if err == nil && !status.AgentRunning && !status.Service.Running && status.ConnectionWanted != nil && !*status.ConnectionWanted {
		return nil
	}
	return m.backend.Disconnect(ctx)
}

func (m *ConnectionManager) connect(ctx context.Context) (bool, error) {
	status, err := m.status(ctx)
	if err != nil {
		return false, err
	}
	if err = ctx.Err(); err != nil {
		return false, err
	}
	if status.Connected() && !(status.Service.Installed && !status.Service.Enabled) {
		return false, nil
	}
	enrolled := false
	if status.NeedsEnrollment() {
		m.mu.Lock()
		m.enrolling = true
		m.mu.Unlock()
		err = m.backend.Enroll(ctx, m.openVerification)
		m.mu.Lock()
		m.enrolling = false
		m.mu.Unlock()
		if err != nil {
			return false, err
		}
		if err = ctx.Err(); err != nil {
			return false, err
		}
		enrolled = true
		status, err = m.status(ctx)
		if err != nil {
			return enrolled, err
		}
	}
	if err = ctx.Err(); err != nil {
		return enrolled, err
	}
	needsEnable := status.Service.Installed && !status.Service.Enabled
	if (status.Connected() || status.Service.Running) && !needsEnable {
		return enrolled, nil
	}
	actionCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	if status.Service.Installed && !needsEnable {
		err = m.backend.Start(actionCtx)
	} else {
		// An installed but disabled unit cannot honor ON at the next login.
		// Repair re-enables registration; starting an active unit is a no-op.
		err = m.backend.RepairBackground(actionCtx)
	}
	if err == nil {
		err = ctx.Err()
	}
	return enrolled, err
}

func (r ConnectionResult) Message() string {
	if r.Err != nil {
		if errors.Is(r.Err, context.DeadlineExceeded) {
			return "The connection action timed out. Check Diagnostics and try again."
		}
		if r.Wanted {
			return "Could not connect Dotway. " + ActionErrorMessage(r.Err)
		}
		return "Could not stop Dotway. " + ActionErrorMessage(r.Err)
	}
	if r.Logout {
		return "Dotway profile logged out."
	}
	if r.Enrolled {
		return "Device enrollment completed. Starting Dotway."
	}
	if r.Wanted {
		return "Connecting Dotway."
	}
	return "Dotway background Agent stopped."
}
