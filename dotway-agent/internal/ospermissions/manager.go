package ospermissions

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"dotway.dev/agent/internal/computer"
)

// System is the operating system side, replaceable in tests.
type System interface {
	// Probe asks for the present state, Held for what this process may use.
	Probe(context.Context) (computer.SystemPermissions, error)
	Held() (computer.SystemPermissions, error)
	// Request puts Dotway into the list of the system, Open shows that list.
	// Request reports a dialog of the system that leads there by itself.
	Request(context.Context, computer.SystemPermission) (dialog bool, err error)
	Open(context.Context, computer.SystemPermission) error
	Ask(ctx context.Context, title string, vietnamese *atomic.Bool, prompt *computer.PromptDecision) (computer.OwnQuestion, error)
	Restart() error
}

type timing struct {
	tick, guiding, watched, idle time.Duration // how often to look
	settle                       time.Duration // between connected and the first question
	retry                        time.Duration // when no badge can be shown
	question                     time.Duration // how long a question stays
	resume                       time.Duration // how long an interrupted guide may go on
	closing                      time.Duration
}

var normal = timing{
	tick: 500 * time.Millisecond, guiding: 1500 * time.Millisecond, watched: 2 * time.Second, idle: 20 * time.Second,
	settle: 1500 * time.Millisecond, retry: 5 * time.Second, question: 5*time.Minute - time.Second,
	resume: 30 * time.Minute, closing: computer.QuestionCloses,
}

// Manager lives as long as the background Agent.
type Manager struct {
	dir, version string
	system       System
	times        timing
	log          func(string, ...any)

	ready     chan struct{}
	readyOnce sync.Once
	language  atomic.Pointer[atomic.Bool]
	touring   atomic.Bool

	looking sync.Mutex // one probe at a time
	mu      sync.Mutex
	state   State
	saved   time.Time
	looked  time.Time
}

func New(stateDir, version string, system System, log func(string, ...any)) *Manager {
	m := &Manager{dir: stateDir, version: version, system: system, times: normal, log: log, ready: make(chan struct{})}
	if previous, err := Read(stateDir); err == nil {
		m.state = previous
	} else {
		m.state = State{Schema: 1}
		for _, id := range Order {
			m.state.Items = append(m.state.Items, Item{ID: id})
		}
	}
	m.state.AgentVersion = version
	return m
}

// Connected is called on every connection. Only the first one of this process
// can start the guide, and only once for this profile.
func (m *Manager) Connected(vietnamese *atomic.Bool) {
	m.language.Store(vietnamese)
	m.readyOnce.Do(func() { close(m.ready) })
}

func (m *Manager) vietnamese() *atomic.Bool {
	if flag := m.language.Load(); flag != nil {
		return flag
	}
	return new(atomic.Bool)
}

func (m *Manager) Run(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.guide(ctx)
	}()
	m.observe(ctx)
	<-done
}

func pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (m *Manager) observe(ctx context.Context) {
	for {
		m.takeRequest(ctx)
		m.mu.Lock()
		due := time.Since(m.looked) >= m.every()
		m.mu.Unlock()
		if due {
			_, _ = m.look(ctx)
		}
		if !pause(ctx, m.times.tick) {
			return
		}
	}
}

func (m *Manager) every() time.Duration {
	if m.touring.Load() {
		return m.times.guiding
	}
	if info, err := os.Stat(filepath.Join(m.dir, watchFile)); err == nil {
		if age := time.Since(info.ModTime()); age > -watchFor && age < watchFor {
			return m.times.watched
		}
	}
	return m.times.idle
}

// look asks the operating system and stores its answer.
func (m *Manager) look(ctx context.Context) (State, error) {
	m.looking.Lock()
	defer m.looking.Unlock()
	now, err := m.system.Probe(ctx)
	held, heldErr := m.system.Held()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.looked = time.Now()
	if err == nil {
		err = heldErr
	}
	if err != nil {
		// Without an answer the old one runs out by itself, see Fresh.
		return m.copy(), err
	}
	changed := m.state.ProbePID != os.Getpid()
	for i := range m.state.Items {
		item := &m.state.Items[i]
		before := *item
		item.Granted, item.Limited = now.Granted(item.ID), now.Limited(item.ID)
		if item.ID == computer.PermissionAccessibility {
			item.Setting = now.ControlSetting
		}
		// A switch between selected apps and global posting changes the
		// event route even though both grants have Accessibility=true.
		item.RestartRequired = item.Granted &&
			(!held.Granted(item.ID) || item.Limited != held.Limited(item.ID))
		if item.Granted {
			item.Opened, item.Skipped = false, false
		}
		if before.Granted != item.Granted || before.RestartRequired != item.RestartRequired || before.Limited != item.Limited || before.Setting != item.Setting {
			changed = true
			m.log("permission=%s granted=%t limited=%t restart_required=%t", item.ID, item.Granted, item.Limited, item.RestartRequired)
		}
	}
	m.state.ProbePID = os.Getpid()
	m.state.UpdatedAt = time.Now().UTC()
	if changed || time.Since(m.saved) >= heartbeat {
		m.save()
	}
	return m.copy(), nil
}

func (m *Manager) copy() State {
	state := m.state
	state.Items = append([]Item(nil), m.state.Items...)
	return state
}

// save needs the lock.
func (m *Manager) save() error {
	err := writeJSON(filepath.Join(m.dir, stateFile), m.state)
	if err != nil {
		m.log("permission state not stored: %v", err)
		return err
	}
	m.saved = time.Now()
	return nil
}

func (m *Manager) change(apply func(*State)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	apply(&m.state)
	return m.save()
}

func (m *Manager) takeRequest(ctx context.Context) {
	var r request
	if readJSON(filepath.Join(m.dir, requestFile), &r) != nil || r.Schema != 1 || len(r.ID) != 16 || !known(r.Permission) {
		return
	}
	m.mu.Lock()
	seen := r.ID == m.state.LastRequest
	m.mu.Unlock()
	if seen {
		return
	}
	_ = m.change(func(s *State) { s.LastRequest = r.ID })
	if age := time.Since(r.At); age > -time.Minute && age < time.Minute {
		m.open(ctx, r.Permission)
	}
}

// open leads to the list in System Settings. It grants nothing.
func (m *Manager) open(ctx context.Context, id computer.SystemPermission) {
	granted := false
	_ = m.change(func(s *State) {
		item := s.item(id)
		granted = item.Granted
		item.Opened = !granted
	})
	m.showSettings(ctx, id, !granted)
}

func (m *Manager) showSettings(ctx context.Context, id computer.SystemPermission, request bool) {
	if ctx.Err() != nil {
		return
	}
	if request {
		dialog, err := m.system.Request(ctx, id)
		if err != nil {
			m.log("permission=%s request: %v", id, err)
		}
		if dialog {
			return // System Settings would hide it
		}
	}
	if err := m.system.Open(ctx, id); err != nil {
		m.log("permission=%s settings: %v", id, err)
	}
}

type outcome int

const (
	granted outcome = iota
	opened
	skipped
	restart
	stopped // the Stop button: no more questions
	lost    // no badge can be shown now
	ended   // the Agent ends
)

// guide asks once, after the first connection. If the Agent has to restart on
// the way, as macOS wants it for Screen Recording, it goes on where it was.
func (m *Manager) guide(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-m.ready:
	}
	started, ok := m.begin()
	if !ok {
		return
	}
	m.touring.Store(true)
	defer m.touring.Store(false)
	if !pause(ctx, m.times.settle) {
		return
	}
	// Keep the serialized order intact for older CLIs and Apps.
	for _, id := range []computer.SystemPermission{computer.PermissionAccessibility, computer.PermissionScreenRecording} {
		result := m.lead(ctx, id, started)
		if result == ended {
			return
		}
		if result == stopped {
			_ = m.change(func(s *State) {
				for i := range s.Items {
					s.Items[i].Skipped = !s.Items[i].Granted
				}
			})
			m.finish()
			return
		}
	}
	if state, err := m.look(ctx); err == nil {
		for _, item := range state.Items {
			if item.RestartRequired {
				if m.ask(ctx, restartPrompt, nil) == restart {
					m.finish()
					if err := m.system.Restart(); err != nil {
						m.log("restart after a permission: %v", err)
					}
					return
				}
				break
			}
		}
	}
	if ctx.Err() == nil {
		m.finish()
	}
}

func (m *Manager) begin() (time.Time, bool) {
	m.mu.Lock()
	guide := m.state.Guide
	m.mu.Unlock()
	if !guide.FinishedAt.IsZero() {
		return time.Time{}, false
	}
	if guide.StartedAt.IsZero() {
		guide.StartedAt = time.Now().UTC()
		// A guide that cannot be remembered would come back at every start.
		if m.change(func(s *State) { s.Guide.StartedAt = guide.StartedAt }) != nil {
			return time.Time{}, false
		}
	} else if time.Since(guide.StartedAt) > m.times.resume {
		m.finish()
		return time.Time{}, false
	}
	return guide.StartedAt, true
}

func (m *Manager) finish() {
	_ = m.change(func(s *State) { s.Guide.FinishedAt = time.Now().UTC() })
}

// requestFirstControl is reached only after an authenticated connection
// and a successful, missing-permission probe. macOS owns the decision.
// The person may choose individual apps, decline, or simply close Settings.
func (m *Manager) requestFirstControl(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	item := m.state.item(computer.PermissionAccessibility)
	if item.Granted || item.Skipped || item.Opened || m.state.Guide.ControlRequested {
		m.mu.Unlock()
		return nil
	}
	m.state.Guide.ControlRequested, item.Opened = true, true
	err := m.save()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	m.showSettings(ctx, computer.PermissionAccessibility, true)
	return nil
}

// lead stays with one permission until macOS confirms it or the person skips it.
func (m *Manager) lead(ctx context.Context, id computer.SystemPermission, started time.Time) outcome {
	for {
		state, err := m.look(ctx)
		if err == nil {
			item := state.item(id)
			if item.Granted {
				return granted
			}
			if item.Skipped {
				return skipped
			}
			if id == computer.PermissionAccessibility && !state.Guide.ControlRequested && !item.Opened {
				if err := m.requestFirstControl(ctx); err != nil {
					m.log("initial control request: %v", err)
					return ended
				}
				continue
			}
			prompt := func(vietnamese bool) computer.BadgePrompt {
				return permissionPrompt(id, item.Setting, item.Opened, vietnamese)
			}
			switch result := m.ask(ctx, prompt, &id); result {
			case opened:
				continue
			case skipped:
				_ = m.change(func(s *State) { s.item(id).Skipped = true })
				return skipped
			case lost:
			default:
				return result
			}
		}
		if ctx.Err() != nil || !pause(ctx, m.times.retry) {
			return ended
		}
		if time.Since(started) > m.times.resume {
			return stopped
		}
	}
}

// ask shows one badge. With id it also ends as soon as macOS has granted that
// permission, whatever the person pressed.
func (m *Manager) ask(ctx context.Context, prompt func(vietnamese bool) computer.BadgePrompt, id *computer.SystemPermission) outcome {
	language := m.vietnamese()
	vietnamese := language.Load()
	deadline := time.Now().Add(m.times.question)
	decision, err := computer.NewPromptDecision(prompt(vietnamese), deadline)
	if err != nil {
		m.log("permission question: %v", err)
		return lost
	}
	badge, err := m.system.Ask(ctx, guideTitle.in(vietnamese), language, decision)
	if err != nil {
		if ctx.Err() != nil {
			return ended
		}
		m.log("permission badge: %v", err)
		return lost
	}
	defer badge.Close()
	expired := time.NewTimer(time.Until(deadline))
	defer expired.Stop()
	ticker := time.NewTicker(m.times.guiding)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			decision.Cancel()
			return ended
		case <-badge.Stopped():
			decision.Cancel()
			if badge.Failed() {
				return lost
			}
			return stopped
		case <-expired.C:
			decision.Expire()
			m.retire(ctx, badge)
			return skipped
		case <-decision.Done():
			answer, _ := decision.Result()
			result := skipped
			if answer.Status == computer.PromptSelected {
				switch answer.OptionID {
				case optionOpen:
					result = opened
					m.open(ctx, *id)
				case optionRestart:
					result = restart
				}
			}
			m.retire(ctx, badge)
			return result
		case <-ticker.C:
			if id == nil {
				continue
			}
			if state, err := m.look(ctx); err == nil && state.item(*id).Granted {
				decision.Cancel()
				m.retire(ctx, badge)
				return granted
			}
		}
	}
}

// retire lets the card close the way it opened, before the next badge.
func (m *Manager) retire(ctx context.Context, badge computer.OwnQuestion) {
	if badge.CollapsePrompt(ctx) == nil {
		pause(ctx, m.times.closing)
	}
}
