package agentctl

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeConnectionBackend struct {
	mu        sync.Mutex
	status    Status
	counts    map[string]int
	hooks     map[string]func(context.Context) error
	active    int
	maxActive int
	order     []string
}

func connectionFixture(enrolled, installed, running bool) *fakeConnectionBackend {
	wanted := running
	state := "stopped"
	if running {
		state = "ready"
	}
	return &fakeConnectionBackend{
		status: Status{Enrolled: enrolled, ConnectionWanted: &wanted,
			Lifecycle: Lifecycle{State: state},
			Service:   ServiceStatus{Installed: installed, Enabled: installed, Running: running}},
		counts: map[string]int{}, hooks: map[string]func(context.Context) error{},
	}
}

func (f *fakeConnectionBackend) call(ctx context.Context, action string) error {
	f.mu.Lock()
	f.counts[action]++
	f.order = append(f.order, action)
	f.active++
	if f.active > f.maxActive {
		f.maxActive = f.active
	}
	hook := f.hooks[action]
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.active--; f.mu.Unlock() }()
	if hook != nil {
		return hook(ctx)
	}
	return nil
}

func (f *fakeConnectionBackend) Status(ctx context.Context) (Status, error) {
	if err := f.call(ctx, "status"); err != nil {
		return Status{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status, nil
}

func (f *fakeConnectionBackend) update(action string, ctx context.Context, change func()) error {
	if err := f.call(ctx, action); err != nil {
		return err
	}
	f.mu.Lock()
	change()
	f.mu.Unlock()
	return nil
}

func (f *fakeConnectionBackend) snapshot() Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

// Up plays the core: sign in, install or start, wait until routed.
func (f *fakeConnectionBackend) Up(ctx context.Context, signingIn func(bool)) (bool, error) {
	f.mu.Lock()
	f.counts["up"]++
	f.mu.Unlock()
	signedIn := false
	if f.snapshot().NeedsEnrollment() {
		signingIn(true)
		err := f.update("enroll", ctx, func() {
			if ctx.Err() == nil {
				f.status.Enrolled = true
				f.status.Lifecycle.State = "enrolled_offline"
			}
		})
		signingIn(false)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			return false, err
		}
		signedIn = true
	}
	running := func() {
		wanted := true
		f.status.ConnectionWanted = &wanted
		f.status.Service.Installed, f.status.Service.Enabled, f.status.Service.Running = true, true, true
		f.status.ManagedBy = "cli"
		f.status.Lifecycle.State = "ready"
	}
	var err error
	switch now := f.snapshot(); {
	case !now.Service.Installed || !now.Service.Enabled || now.ManagedBy == "app":
		err = f.update("install", ctx, running)
	case !now.Service.Running:
		err = f.update("start", ctx, running)
	}
	for err == nil && !f.snapshot().Connected() {
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return signedIn, err
}

func (f *fakeConnectionBackend) Down(ctx context.Context) error {
	return f.update("stop", ctx, func() {
		wanted := false
		f.status.ConnectionWanted = &wanted
		f.status.Service.Running = false
		f.status.AgentRunning = false
		f.status.Lifecycle.State = "stopped"
	})
}

func (f *fakeConnectionBackend) LogoutProfile(ctx context.Context) error {
	return f.update("logout", ctx, func() {
		wanted := false
		f.status.ConnectionWanted = &wanted
		f.status.Enrolled = false
		f.status.Service.Running = false
		f.status.Lifecycle.State = "logged_out"
	})
}

func waitSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for controlled operation")
	}
}

func waitSettled(t *testing.T, m *ConnectionManager) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for m.State().Pending {
		if time.Now().After(deadline) {
			t.Fatal("connection intent did not settle")
		}
		time.Sleep(time.Millisecond)
	}
}

func checkConnection(t *testing.T, f *fakeConnectionBackend, running bool) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.status.Service.Running != running {
		t.Fatalf("running=%v, want=%v; counts=%v", f.status.Service.Running, running, f.counts)
	}
	if f.maxActive > 1 {
		t.Fatalf("overlapping Core operations: %d", f.maxActive)
	}
}

func TestConnectionFreshOpenDoesNotStartAgent(t *testing.T) {
	f := connectionFixture(false, false, false)
	m := NewConnectionManager(f, nil)
	if m.State().Pending || f.status.SwitchOn() || len(f.counts) != 0 {
		t.Fatal("opening desktop started an action")
	}
}

func TestConnectionApprovalAutomaticallyStarts(t *testing.T) {
	f := connectionFixture(false, false, false)
	m := NewConnectionManager(f, nil)
	m.Request(true)
	waitSettled(t, m)
	checkConnection(t, f, true)
	if f.counts["enroll"] != 1 || f.counts["install"] != 1 {
		t.Fatalf("first approval did not install/start exactly once: %v", f.counts)
	}
}

func TestConnectionOnAndOffAreIdempotent(t *testing.T) {
	f := connectionFixture(true, true, false)
	m := NewConnectionManager(f, nil)
	m.Request(true)
	waitSettled(t, m)
	m.Request(true)
	waitSettled(t, m)
	m.Request(false)
	waitSettled(t, m)
	m.Request(false)
	waitSettled(t, m)
	checkConnection(t, f, false)
	if f.counts["start"] != 1 || f.counts["stop"] != 1 || f.counts["enroll"] != 0 {
		t.Fatalf("repeated intent repeated an OS mutation: %v", f.counts)
	}
}

func TestConnectionStaleReadyStartsStoppedAgent(t *testing.T) {
	f := connectionFixture(true, true, false)
	f.status.Lifecycle.State = "ready"
	m := NewConnectionManager(f, nil)
	m.Request(true)
	waitSettled(t, m)
	checkConnection(t, f, true)
	if f.counts["start"] != 1 {
		t.Fatalf("stale ready skipped start: %v", f.counts)
	}
}

func TestConnectionOffCancelsEnrollmentAndLateApproval(t *testing.T) {
	f := connectionFixture(false, false, false)
	entered := make(chan struct{})
	f.hooks["enroll"] = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return nil // Simulate approval racing with cancellation.
	}
	m := NewConnectionManager(f, nil)
	m.Request(true)
	waitSignal(t, entered)
	if !m.State().Enrolling {
		t.Fatal("enrollment state not visible")
	}
	m.Request(false)
	waitSettled(t, m)
	checkConnection(t, f, false)
	if f.counts["install"] != 0 || f.counts["start"] != 0 {
		t.Fatalf("late approval restarted Agent: %v", f.counts)
	}
	if m.State().Failure != "" {
		t.Fatal("superseded enrollment error leaked")
	}
}

func TestConnectionOnThenOffDuringStart(t *testing.T) {
	f := connectionFixture(true, true, false)
	entered := make(chan struct{})
	f.hooks["start"] = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return nil // systemd may have accepted the start before CLI cancellation.
	}
	m := NewConnectionManager(f, nil)
	m.Request(true)
	waitSignal(t, entered)
	m.Request(false)
	waitSettled(t, m)
	checkConnection(t, f, false)
	if f.counts["stop"] != 1 {
		t.Fatalf("accepted start was not stopped: %v", f.counts)
	}
}

func TestConnectionOffThenOnFinishesStopFirst(t *testing.T) {
	f := connectionFixture(true, true, true)
	entered, release := make(chan struct{}), make(chan struct{})
	f.hooks["stop"] = func(ctx context.Context) error {
		close(entered)
		select {
		case <-ctx.Done():
			return errors.New("stop was incorrectly canceled by ON")
		case <-release:
			return nil
		}
	}
	m := NewConnectionManager(f, nil)
	m.Request(false)
	waitSignal(t, entered)
	m.Request(true)
	close(release)
	waitSettled(t, m)
	checkConnection(t, f, true)
	if f.counts["stop"] != 1 || f.counts["start"] != 1 {
		t.Fatalf("bad order: %v", f.order)
	}
}

func TestConnectionRapidToggleLastIntentWins(t *testing.T) {
	for _, final := range []bool{true, false} {
		name := "OFF"
		if final {
			name = "ON"
		}
		t.Run(name, func(t *testing.T) {
			f := connectionFixture(true, true, false)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			f.hooks["start"] = func(context.Context) error {
				once.Do(func() { close(entered); <-release })
				return nil
			}
			m := NewConnectionManager(f, nil)
			m.Request(true)
			waitSignal(t, entered)
			for i := 0; i < 10; i++ {
				m.Request(i%2 == 0)
			}
			m.Request(final)
			close(release)
			waitSettled(t, m)
			checkConnection(t, f, final)
			if f.counts["enroll"] != 0 {
				t.Fatal("toggle reenrolled device")
			}
		})
	}
}

func TestConnectionOffDuringInstallStopsLateService(t *testing.T) {
	f := connectionFixture(true, false, false)
	entered, release := make(chan struct{}), make(chan struct{})
	f.hooks["install"] = func(context.Context) error {
		close(entered)
		<-release
		return nil
	}
	m := NewConnectionManager(f, nil)
	m.Request(true)
	waitSignal(t, entered)
	m.Request(false)
	close(release)
	waitSettled(t, m)
	checkConnection(t, f, false)
	if f.counts["stop"] != 1 {
		t.Fatalf("late install escaped OFF: %v", f.counts)
	}
}

func TestConnectionOffDuringHandshake(t *testing.T) {
	f := connectionFixture(true, true, true)
	f.status.Lifecycle.State = "connecting"
	m := NewConnectionManager(f, nil)
	m.Request(false)
	waitSettled(t, m)
	checkConnection(t, f, false)
}

func TestConnectionSlowProbeDoesNotBlockOffRequest(t *testing.T) {
	f := connectionFixture(true, true, false)
	entered := make(chan struct{})
	var once sync.Once
	f.hooks["status"] = func(ctx context.Context) error {
		var wait bool
		once.Do(func() { close(entered); wait = true })
		if wait {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	m := NewConnectionManager(f, nil)
	m.Request(true)
	waitSignal(t, entered)
	m.Request(false)
	waitSettled(t, m)
	checkConnection(t, f, false)
}

func TestConnectionStartFailureSettlesAndAllowsRetry(t *testing.T) {
	f := connectionFixture(true, true, false)
	f.hooks["start"] = func(context.Context) error { return errors.New("start denied") }
	m := NewConnectionManager(f, nil)
	m.Request(true)
	waitSettled(t, m)
	if m.State().Failure == "" {
		t.Fatal("failed start not surfaced")
	}
	f.mu.Lock()
	delete(f.hooks, "start")
	f.mu.Unlock()
	m.Request(true)
	waitSettled(t, m)
	checkConnection(t, f, true)
	if m.State().Failure != "" {
		t.Fatal("failure survived successful retry")
	}
}

func TestConnectionLogoutCancelsLateEnrollment(t *testing.T) {
	f := connectionFixture(false, false, false)
	entered := make(chan struct{})
	f.hooks["enroll"] = func(ctx context.Context) error { close(entered); <-ctx.Done(); return nil }
	m := NewConnectionManager(f, nil)
	m.Request(true)
	waitSignal(t, entered)
	if err := m.Logout(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitSettled(t, m)
	checkConnection(t, f, false)
	if f.status.Enrolled || f.counts["install"] != 0 || f.counts["start"] != 0 {
		t.Fatalf("logout resurrected profile: %v", f.counts)
	}
}

func TestConnectionLogoutBarrierThenOnEnrollsAgain(t *testing.T) {
	f := connectionFixture(true, true, true)
	entered, release := make(chan struct{}), make(chan struct{})
	f.hooks["logout"] = func(context.Context) error { close(entered); <-release; return nil }
	m := NewConnectionManager(f, nil)
	done := make(chan error, 1)
	go func() { done <- m.Logout(t.Context()) }()
	waitSignal(t, entered)
	m.Request(true)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	waitSettled(t, m)
	checkConnection(t, f, true)
	if f.counts["logout"] != 1 || f.counts["enroll"] != 1 {
		t.Fatalf("new ON bypassed logout/new enrollment: %v", f.counts)
	}
}

func TestConnectionReopenPreservesOffIntent(t *testing.T) {
	f := connectionFixture(true, true, false)
	m := NewConnectionManager(f, nil)
	if m.State().Pending || f.status.SwitchOn() {
		t.Fatal("reopen changed durable OFF")
	}
	if len(f.counts) != 0 {
		t.Fatal("reopen touched service")
	}
}

func TestConnectionAuthFailureSwitchStaysOff(t *testing.T) {
	wanted := true
	for _, state := range []string{"auth_required", "revoked", "logged_out"} {
		status := Status{Enrolled: true, ConnectionWanted: &wanted, Lifecycle: Lifecycle{State: state}}
		if status.SwitchOn() {
			t.Fatalf("%s must require explicit user action", state)
		}
	}
}

func TestConnectionAuthPresentationSurvivesMissingPairing(t *testing.T) {
	status := Status{Lifecycle: Lifecycle{State: "auth_required"}}
	state, _ := status.Presentation()
	if state != "Sign in required" || status.SwitchOn() {
		t.Fatalf("authorization error masked by missing cache: %s", state)
	}
}

func TestConnectionOnReenablesInstalledDisabledService(t *testing.T) {
	for _, running := range []bool{false, true} {
		name := "stopped"
		if running {
			name = "connected"
		}
		t.Run(name, func(t *testing.T) {
			f := connectionFixture(true, true, running)
			f.status.Service.Enabled = false
			m := NewConnectionManager(f, nil)
			m.Request(true)
			waitSettled(t, m)
			checkConnection(t, f, true)
			if !f.status.Service.Enabled || !f.status.Enrolled || f.counts["install"] != 1 || f.counts["enroll"] != 0 {
				t.Fatalf("ON did not restore login registration without reenrollment: %+v counts=%v", f.status, f.counts)
			}
			m.Request(true)
			waitSettled(t, m)
			if f.counts["install"] != 1 || f.counts["start"] != 0 {
				t.Fatalf("repeated ON repeated repair/start: %v", f.counts)
			}
			m.Request(false)
			waitSettled(t, m)
			checkConnection(t, f, false)
			if !f.status.Service.Installed || !f.status.Enrolled || *f.status.ConnectionWanted {
				t.Fatalf("OFF removed registration/pairing or lost stopped intent: %+v", f.status)
			}
		})
	}
}

func TestConnectionShutdownCancelsAndWaitsForPendingEnrollment(t *testing.T) {
	f := connectionFixture(false, false, false)
	entered, exited := make(chan struct{}), make(chan struct{})
	f.hooks["enroll"] = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		close(exited)
		return ctx.Err()
	}
	m := NewConnectionManager(f, nil)
	m.Request(true)
	waitSignal(t, entered)
	if err := m.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	default:
		t.Fatal("shutdown returned before enrollment worker exited")
	}
	checkConnection(t, f, false)
	if m.State().Pending || f.counts["install"] != 0 || f.counts["start"] != 0 || f.counts["stop"] != 0 {
		t.Fatalf("shutdown changed service state or left pending work: %v", f.counts)
	}
	m.Request(true)
	if f.counts["enroll"] != 1 || m.State().Pending {
		t.Fatal("closed desktop accepted new interactive enrollment")
	}
}

func TestConnectionShutdownPreservesSettledIntentAndAgent(t *testing.T) {
	for _, running := range []bool{false, true} {
		name := "OFF"
		if running {
			name = "ON"
		}
		t.Run(name, func(t *testing.T) {
			f := connectionFixture(true, true, running)
			m := NewConnectionManager(f, nil)
			m.Request(running)
			waitSettled(t, m)
			beforeCalls := len(f.order)
			if err := m.Shutdown(t.Context()); err != nil {
				t.Fatal(err)
			}
			checkConnection(t, f, running)
			if *f.status.ConnectionWanted != running || len(f.order) != beforeCalls || f.counts["stop"] != 0 {
				t.Fatalf("desktop Quit changed established runtime state: %+v calls=%v", f.status, f.counts)
			}
		})
	}
}

func TestConnectionShutdownFinishesAcceptedOff(t *testing.T) {
	f := connectionFixture(true, true, true)
	entered, release := make(chan struct{}), make(chan struct{})
	f.hooks["stop"] = func(ctx context.Context) error {
		close(entered)
		select {
		case <-ctx.Done():
			return errors.New("shutdown canceled an accepted OFF")
		case <-release:
			return nil
		}
	}
	m := NewConnectionManager(f, nil)
	m.Request(false)
	waitSignal(t, entered)
	done := make(chan error, 1)
	go func() { done <- m.Shutdown(t.Context()) }()
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	checkConnection(t, f, false)
	if *f.status.ConnectionWanted || f.counts["stop"] != 1 {
		t.Fatalf("shutdown lost OFF intent: %+v calls=%v", f.status, f.counts)
	}
}

func TestT009RunningAgentDoesNotSettleBeforeTruthfulReady(t *testing.T) {
	f := connectionFixture(true, true, true)
	f.mu.Lock()
	f.status.Lifecycle.State = "initializing_tools"
	f.mu.Unlock()
	completed := make(chan ConnectionResult, 1)
	m := NewConnectionManager(f, func(result ConnectionResult) { completed <- result })

	started := time.Now()
	m.Request(true)
	select {
	case result := <-completed:
		t.Fatalf("connection settled before routed readiness: %+v after %s", result, time.Since(started))
	case <-time.After(75 * time.Millisecond):
	}

	readyAt := time.Now()
	f.mu.Lock()
	f.status.Lifecycle.State = "ready"
	f.mu.Unlock()
	select {
	case result := <-completed:
		completedAt := time.Now()
		if result.Err != nil {
			t.Fatalf("truthful readiness returned error: %v", result.Err)
		}
		if elapsed := completedAt.Sub(readyAt); elapsed > 750*time.Millisecond {
			t.Fatalf("worker propagated routed readiness too slowly: %s", elapsed)
		}
		t.Logf("T009 desktop timing request_to_ready_signal=%s ready_to_completion=%s total=%s", readyAt.Sub(started), completedAt.Sub(readyAt), completedAt.Sub(started))
	case <-time.After(time.Second):
		t.Fatal("connection did not settle after routed readiness")
	}
}

// Spec 013: an Agent of an earlier App, or another version, goes to the core
// even while it is connected; everything else stays untouched.
func TestConnectionHandsAnOldAgentToTheCore(t *testing.T) {
	inPlace := InPlace
	t.Cleanup(func() { InPlace = inPlace })
	InPlace = false
	f := connectionFixture(true, true, true)
	f.status.ManagedBy = "app"
	m := NewConnectionManager(f, nil)
	m.Request(true)
	waitSettled(t, m)
	checkConnection(t, f, true)
	if f.counts["up"] != 1 || f.counts["install"] != 1 || f.status.ManagedBy != "cli" {
		t.Fatalf("the App kept its own Agent: %+v %v", f.status, f.counts)
	}
	m.Request(true)
	waitSettled(t, m)
	if f.counts["up"] != 1 {
		t.Fatalf("a connection that is as it should be was touched: %v", f.counts)
	}

	for name, tc := range map[string]struct {
		status Status
		want   bool
	}{
		"same version":        {Status{Version: "2.0.0-rc.14", ManagedBy: "cli", Lifecycle: Lifecycle{Details: map[string]any{"agent_version": "2.0.0-rc.14"}}}, false},
		"other version":       {Status{Version: "2.0.0-rc.14", ManagedBy: "cli", Lifecycle: Lifecycle{Details: map[string]any{"agent_version": "2.0.0-rc.13"}}}, true},
		"never reported":      {Status{Version: "2.0.0-rc.14", ManagedBy: "cli"}, false},
		"nothing registered":  {Status{Version: "2.0.0-rc.14", ManagedBy: "none"}, false},
		"older App, no field": {Status{}, false},
	} {
		if got := tc.status.NeedsCore(); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	InPlace = true
	if (Status{ManagedBy: "app"}).NeedsCore() {
		t.Error("an App that keeps its Agent inside asked for a move")
	}
}

// The person runs "dotway run" in a terminal: the App shows that connection
// and does not start a second Agent by itself.
func TestAgentInATerminal(t *testing.T) {
	wanted := true
	fixture := Status{
		Enrolled: true, ConnectionWanted: &wanted, Version: "2.0.0", ManagedBy: "app",
		Lifecycle: Lifecycle{State: "ready", Details: map[string]any{"agent_version": "1.0.0"}},
		Service:   ServiceStatus{Manager: "systemd-user"},
		Agent:     &AgentProcess{PID: 4711},
	}
	status := probeReadinessFixture(t, fixture)
	if state, detail := status.Presentation(); state != "Connected" || detail != terminalDetail {
		t.Errorf("%q %q", state, detail)
	}
	if !status.AgentRunning || !status.Connected() || !status.SwitchOn() || !status.InTerminal() || status.NeedsCore() {
		t.Errorf("%+v", status)
	}
	if _, ok := status.AgentPID(); ok {
		t.Error("the PID of a terminal Agent was taken for the service")
	}
	if status.ServiceSummary() != "Agent: running in a terminal" {
		t.Error(status.ServiceSummary())
	}
	for _, state := range []string{"connecting", "reconnecting"} {
		fixture.Lifecycle.State = state
		if got, _ := probeReadinessFixture(t, fixture).Presentation(); got == "Offline" || got == "Connected" {
			t.Errorf("%s is shown as %s", state, got)
		}
	}

	// The background Agent of Linux names itself as well.
	fixture.Lifecycle.State = "ready"
	fixture.Agent.Background, fixture.Service.Running, fixture.Service.Installed = true, true, true
	if status = probeReadinessFixture(t, fixture); status.InTerminal() || !status.NeedsCore() || !status.Connected() {
		t.Errorf("%+v", status)
	}

	// Asked for the background one, or to turn off.
	backend := connectionFixture(true, false, false)
	backend.status.Agent, backend.status.AgentRunning = &AgentProcess{PID: 4711}, true
	backend.status.Lifecycle.State, backend.status.ConnectionWanted = "ready", &wanted
	manager := NewConnectionManager(backend, nil)
	if _, err := manager.connect(t.Context()); err != nil || backend.counts["up"] != 1 {
		t.Errorf("%v, %v", err, backend.counts)
	}
	if err := manager.disconnect(t.Context()); err != nil || backend.counts["stop"]+backend.counts["down"] == 0 {
		t.Errorf("%v, %v", err, backend.counts)
	}
}
