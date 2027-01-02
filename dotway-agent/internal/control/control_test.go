package control

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dotway.dev/agent/internal/remote"
	"dotway.dev/agent/internal/service"
)

// fakeHost models one user's service manager. behaviour decides what an Agent
// binary writes when it starts.
type fakeHost struct {
	t          *testing.T
	registered service.Config
	installed  bool
	enabled    bool
	running    bool
	behaviour  map[string]func(stateDir string) bool // returns whether it keeps running
	calls      []string
	installErr error
	statusErr  error
	signIns    int
	signInErr  error
	onStop     func()
}

func (f *fakeHost) Registration(context.Context) (service.Registration, error) {
	if !f.installed {
		return service.Registration{Schema: 1}, nil
	}
	return service.Registration{Schema: 1, Installed: true, BinaryPath: f.registered.BinaryPath, StateDir: f.registered.StateDir, ServerURL: f.registered.ServerURL}, nil
}

func (f *fakeHost) ServiceStatus() (service.Status, error) {
	return service.Status{Installed: f.installed, Enabled: f.enabled, Running: f.running}, f.statusErr
}

func (f *fakeHost) InstallService(cfg service.Config) error {
	f.calls = append(f.calls, "install "+filepath.Base(cfg.BinaryPath))
	if f.installErr != nil {
		return f.installErr
	}
	f.registered, f.installed, f.enabled = cfg, true, true
	return nil
}

func (f *fakeHost) StartService() error {
	f.calls = append(f.calls, "start "+filepath.Base(f.registered.BinaryPath))
	if f.running {
		return nil
	}
	run := f.behaviour[f.registered.BinaryPath]
	if run == nil {
		run = connects
	}
	f.running = run(f.registered.StateDir)
	return nil
}

func (f *fakeHost) StopService() error {
	f.calls = append(f.calls, "stop")
	f.running = false
	if f.onStop != nil {
		f.onStop()
	}
	return nil
}

func (f *fakeHost) SignIn(_ context.Context, profile Profile, pending func(string, string)) error {
	f.signIns++
	pending("ABC123DEF456", "https://portal.example.test/verify")
	if f.signInErr != nil {
		return f.signInErr
	}
	pair(f.t, profile.StateDir)
	return nil
}

func pair(t *testing.T, stateDir string) {
	t.Helper()
	if err := remote.SavePairing(stateDir, remote.Pairing{Server: "https://gateway.example.test", DeviceID: "pc111111111111111111", RequestID: "request", ApprovalStatus: "approved"}); err != nil {
		t.Fatal(err)
	}
}

func lifecycle(state string) func(string) bool {
	return func(dir string) bool {
		time.Sleep(2 * time.Millisecond) // later than the caller's timestamp
		_ = remote.WriteLifecycle(dir, state, nil)
		return true
	}
}

func connects(dir string) bool { return lifecycle("ready")(dir) }

func silent(string) bool  { return true }
func crashes(string) bool { return false }

type fakeRuntimes struct {
	next   string
	err    error
	pruned []string
}

func (r *fakeRuntimes) Install(context.Context, string) (string, error) { return r.next, r.err }
func (r *fakeRuntimes) Owns(path string) bool                           { return filepath.Base(filepath.Dir(path)) == "runtime" }
func (r *fakeRuntimes) Prune(keep ...string)                            { r.pruned = keep }

type recorder struct{ steps, codes []string }

func (r *recorder) Step(id, state string)       { r.steps = append(r.steps, id+":"+state) }
func (r *recorder) Verification(code, _ string) { r.codes = append(r.codes, code) }

const (
	cliOld = "/runtime/old"
	cliNew = "/runtime/new"
	appBin = "/app/dotway-agent"
)

type fixture struct {
	host     *fakeHost
	runtimes *fakeRuntimes
	report   *recorder
	control  *Controller
	state    string
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{
		host:     &fakeHost{t: t, behaviour: map[string]func(string) bool{}},
		runtimes: &fakeRuntimes{next: cliNew}, report: &recorder{}, state: t.TempDir(),
	}
	f.control = &Controller{
		Backend: f.host, Runtimes: f.runtimes, Version: "1.0.0", Report: f.report,
		ConnectTimeout: 250 * time.Millisecond, StartGrace: 40 * time.Millisecond, Poll: 5 * time.Millisecond,
	}
	return f
}

// connectedWith is a device that is online with the given registered binary.
func connectedWith(t *testing.T, binary string) *fixture {
	f := newFixture(t)
	pair(t, f.state)
	f.host.registered = service.Config{BinaryPath: binary, StateDir: f.state, ServerURL: "https://gateway.example.test"}
	f.host.installed, f.host.enabled, f.host.running = true, true, true
	if err := remote.WriteLifecycle(f.state, "ready", nil); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) up(t *testing.T, options UpOptions) (UpResult, error) {
	t.Helper()
	explicit := ""
	if !f.host.installed {
		explicit = f.state
	}
	profile, err := f.control.Profile(t.Context(), explicit, "")
	if err != nil {
		t.Fatal(err)
	}
	return f.control.Up(t.Context(), profile, options)
}

func wantCode(t *testing.T, err error, code string) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Code != code {
		t.Fatalf("got error %v (%s), want code %s", err, codeOf(err), code)
	}
	return e
}

func TestUpTakesANewComputerToConnected(t *testing.T) {
	f := newFixture(t)
	result, err := f.up(t, UpOptions{})
	if err != nil || !result.SignedIn || result.Already || result.Updated {
		t.Fatalf("%+v %v", result, err)
	}
	if want := []string{"install new", "start new"}; !slices.Equal(f.host.calls, want) {
		t.Fatalf("calls %v", f.host.calls)
	}
	if want := []string{"runtime:running", "runtime:done", "sign_in:running", "sign_in:done", "register:running", "register:done", "start:running", "start:done", "connect:running", "connect:done"}; !slices.Equal(f.report.steps, want) {
		t.Fatalf("steps %v", f.report.steps)
	}
	if !slices.Equal(f.report.codes, []string{"ABC123DEF456"}) {
		t.Fatalf("codes %v", f.report.codes)
	}
	if f.host.registered.ServerURL != remote.DefaultGateway {
		t.Fatalf("server %q", f.host.registered.ServerURL)
	}
}

func TestUpTwiceChangesNothing(t *testing.T) {
	f := connectedWith(t, cliNew)
	result, err := f.up(t, UpOptions{})
	if err != nil || !result.Already || len(f.host.calls) != 0 || f.host.signIns != 0 {
		t.Fatalf("%+v %v calls %v", result, err, f.host.calls)
	}
}

func TestAnOlderCommandKeepsTheNewerRuntime(t *testing.T) {
	f := connectedWith(t, cliOld)
	result, err := f.up(t, UpOptions{Keep: true})
	if err != nil || !result.Already || result.BinaryPath != cliOld || len(f.host.calls) != 0 {
		t.Fatalf("%+v %v calls %v", result, err, f.host.calls)
	}
}

func TestUpAfterDownStartsWithoutRegisteringAgain(t *testing.T) {
	f := connectedWith(t, cliNew)
	profile, _ := f.control.Profile(t.Context(), "", "")
	if err := f.control.Down(profile); err != nil {
		t.Fatal(err)
	}
	if wanted, _ := remote.ConnectionWanted(f.state); wanted || f.host.running {
		t.Fatal("down left the Agent on")
	}
	f.host.calls = nil
	if _, err := f.up(t, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if wanted, _ := remote.ConnectionWanted(f.state); !wanted || !slices.Equal(f.host.calls, []string{"start new"}) || f.host.signIns != 0 {
		t.Fatalf("wanted %v calls %v", wanted, f.host.calls)
	}
}

func TestUpdateReplacesTheRuntimeAndKeepsOneOldCopy(t *testing.T) {
	f := connectedWith(t, cliOld)
	result, err := f.up(t, UpOptions{})
	if err != nil || !result.Updated || result.SignedIn {
		t.Fatalf("%+v %v", result, err)
	}
	if want := []string{"stop", "install new", "start new"}; !slices.Equal(f.host.calls, want) {
		t.Fatalf("calls %v", f.host.calls)
	}
	if !slices.Equal(f.runtimes.pruned, []string{cliNew, cliOld}) {
		t.Fatalf("kept %v", f.runtimes.pruned)
	}
}

func TestFailedUpdateRestoresTheFormerRuntime(t *testing.T) {
	for name, behaviour := range map[string]struct {
		run  func(string) bool
		code string
	}{
		"crash":             {crashes, CodeStartFailed},
		"never connects":    {silent, CodeConnectTimeout},
		"stays reconnected": {lifecycle("reconnecting"), CodeConnectTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			f := connectedWith(t, cliOld)
			f.host.behaviour[cliNew] = behaviour.run
			_, err := f.up(t, UpOptions{})
			if e := wantCode(t, err, behaviour.code); !e.Restored {
				t.Fatalf("not restored: %v", err)
			}
			if f.host.registered.BinaryPath != cliOld || !f.host.running {
				t.Fatalf("registered %s running %v", f.host.registered.BinaryPath, f.host.running)
			}
			if f.runtimes.pruned != nil {
				t.Fatal("runtimes were pruned after a failure")
			}
		})
	}
}

// A machine that was already offline must keep the new version: going back
// would not bring the network back.
func TestOfflineUpdateIsNotRolledBack(t *testing.T) {
	f := connectedWith(t, cliOld)
	_ = remote.WriteLifecycle(f.state, "reconnecting", nil)
	f.host.behaviour[cliNew] = lifecycle("reconnecting")
	_, err := f.up(t, UpOptions{})
	if e := wantCode(t, err, CodeConnectTimeout); e.Restored || f.host.registered.BinaryPath != cliNew {
		t.Fatalf("%+v registered %s", e, f.host.registered.BinaryPath)
	}
}

func TestStaleReadyStateIsNotConnected(t *testing.T) {
	f := connectedWith(t, cliNew)
	f.host.running = false // the process died and left "ready" behind
	f.host.behaviour[cliNew] = silent
	_, err := f.up(t, UpOptions{})
	wantCode(t, err, CodeConnectTimeout)
}

func TestRuntimeThatCannotStartChangesNothing(t *testing.T) {
	f := connectedWith(t, cliOld)
	f.runtimes.err = errors.New("no execute permission")
	_, err := f.up(t, UpOptions{})
	wantCode(t, err, CodeFailed)
	if len(f.host.calls) != 0 || !f.host.running {
		t.Fatalf("calls %v running %v", f.host.calls, f.host.running)
	}
}

func TestAppRegistrationIsControlledNotReplaced(t *testing.T) {
	f := connectedWith(t, appBin)
	profile, err := f.control.Profile(t.Context(), "", "")
	if err != nil || profile.Owner != OwnerOther || profile.StateDir != f.state {
		t.Fatalf("%+v %v", profile, err)
	}
	if err = f.control.Down(profile); err != nil {
		t.Fatal(err)
	}
	f.host.calls = nil
	if _, err = f.up(t, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.host.calls, []string{"start dotway-agent"}) || f.host.registered.BinaryPath != appBin {
		t.Fatalf("calls %v", f.host.calls)
	}
	result, err := f.up(t, UpOptions{TakeOver: true})
	if err != nil || !result.Updated || f.host.registered.BinaryPath != cliNew || f.host.registered.StateDir != f.state {
		t.Fatalf("%+v %v %+v", result, err, f.host.registered)
	}
}

func TestRevokedDeviceSignsInOnce(t *testing.T) {
	f := connectedWith(t, cliNew)
	f.host.running = false
	_ = remote.WriteLifecycle(f.state, "offline", nil)
	f.host.behaviour[cliNew] = func(dir string) bool {
		if f.host.signIns == 0 {
			lifecycle("revoked")(dir)
			return false
		}
		return connects(dir)
	}
	result, err := f.up(t, UpOptions{})
	if err != nil || !result.SignedIn || f.host.signIns != 1 {
		t.Fatalf("%+v %v signIns %d", result, err, f.host.signIns)
	}

	g := newFixture(t)
	g.host.behaviour[cliNew] = lifecycle("revoked")
	_, err = g.up(t, UpOptions{})
	wantCode(t, err, CodeRejected)
	if g.host.signIns != 1 {
		t.Fatalf("asked to sign in %d times", g.host.signIns)
	}
}

func TestSignInFailures(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{{context.DeadlineExceeded, CodeSignInTimeout}, {context.Canceled, CodeInterrupted}, {errors.New("rejected"), CodeSignInFailed}} {
		f := newFixture(t)
		f.host.signInErr = tc.err
		_, err := f.up(t, UpOptions{})
		wantCode(t, err, tc.code)
		if len(f.host.calls) != 0 {
			t.Fatalf("a failed sign-in changed the service: %v", f.host.calls)
		}
	}
}

func TestInterruptAfterStopStillStartsTheAgent(t *testing.T) {
	f := connectedWith(t, cliOld)
	f.host.behaviour[cliNew] = silent
	ctx, cancel := context.WithCancel(t.Context())
	f.host.onStop = cancel
	profile, _ := f.control.Profile(ctx, "", "")
	_, err := f.control.Up(ctx, profile, UpOptions{})
	wantCode(t, err, CodeInterrupted)
	if !f.host.running || !slices.Equal(f.host.calls, []string{"stop", "install new", "start new"}) {
		t.Fatalf("running %v calls %v", f.host.running, f.host.calls)
	}
}

func TestNoServiceManager(t *testing.T) {
	f := newFixture(t)
	f.host.statusErr = errors.New("no user service manager")
	_, err := f.up(t, UpOptions{})
	wantCode(t, err, CodeServiceUnavailable)
	if f.host.signIns != 0 {
		t.Fatal("asked to sign in although nothing could be started")
	}
}

func TestExplicitProfileCannotHijackTheRegistration(t *testing.T) {
	f := connectedWith(t, cliNew)
	_, err := f.control.Profile(t.Context(), t.TempDir(), "")
	wantCode(t, err, CodeManagedElsewhere)
	if _, err = f.control.Profile(t.Context(), f.state, ""); err != nil {
		t.Fatal(err)
	}
}

func TestAnotherGatewayNeedsALogoutFirst(t *testing.T) {
	f := connectedWith(t, cliNew)
	_, err := f.control.Profile(t.Context(), "", "https://other.example.test")
	wantCode(t, err, CodeManagedElsewhere)
	if _, err = f.control.Profile(t.Context(), "", "https://Gateway.example.test/"); err != nil {
		t.Fatal(err)
	}
}

func TestPlanLimitKeepsTheAgentAndTheApproval(t *testing.T) {
	f := newFixture(t)
	f.host.behaviour[cliNew] = lifecycle("suspended")
	_, err := f.up(t, UpOptions{})
	wantCode(t, err, CodePlanLimit)
	if !f.host.running || f.host.signIns != 1 {
		t.Fatalf("running %v, signIns %d", f.host.running, f.host.signIns)
	}

	g := connectedWith(t, cliNew)
	_ = remote.WriteLifecycle(g.state, "suspended", nil)
	g.host.behaviour[cliNew] = lifecycle("suspended")
	before := g.host.signIns
	_, err = g.up(t, UpOptions{})
	wantCode(t, err, CodePlanLimit)
	if !g.host.running || g.host.signIns != before {
		t.Fatalf("running %v, asked for a new approval %v", g.host.running, g.host.signIns != before)
	}
	g.host.behaviour[cliNew] = connects // the owner has restored it
	if _, err = g.up(t, UpOptions{}); err != nil || g.host.signIns != before {
		t.Fatalf("%v, asked for a new approval %v", err, g.host.signIns != before)
	}
}

// inTerminal says that the person started "dotway run" and that it connected.
func (f *fixture) inTerminal(t *testing.T) *bool {
	t.Helper()
	working := true
	look, end := workingAgent, endAgent
	t.Cleanup(func() { workingAgent, endAgent = look, end })
	workingAgent = func(string) (service.AgentProcess, bool) {
		if working {
			return service.AgentProcess{PID: 4711}, true
		}
		return service.AgentProcess{PID: 4712, Background: true}, f.host.running
	}
	endAgent = func(context.Context, string) error {
		if working {
			f.host.calls = append(f.host.calls, "end terminal")
			working = false
			return remote.WriteLifecycle(f.state, "offline", nil)
		}
		return nil
	}
	pair(t, f.state)
	if err := remote.WriteLifecycle(f.state, "ready", nil); err != nil {
		t.Fatal(err)
	}
	return &working
}

func TestAnAgentInATerminalIsConnected(t *testing.T) {
	f := newFixture(t)
	working := f.inTerminal(t)
	state := f.control.State(f.state)
	if !state.Connected() || !state.Running() || !state.InTerminal() || state.Service.Running {
		t.Fatalf("%+v", state)
	}
	*working = false
	if state = f.control.State(f.state); state.Connected() || state.Running() {
		t.Fatalf("connected without any Agent: %+v", state)
	}
}

func TestUpMovesATerminalAgentToTheBackground(t *testing.T) {
	f := newFixture(t)
	f.inTerminal(t)
	if _, err := f.up(t, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	// Never two at the same time.
	if !slices.Equal(f.host.calls, []string{"end terminal", "install new", "start new"}) {
		t.Fatalf("calls %v", f.host.calls)
	}
	if state := f.control.State(f.state); !state.Connected() || state.InTerminal() || f.host.signIns != 0 {
		t.Fatalf("%+v, %d sign-ins", state, f.host.signIns)
	}
}

func TestUpStartsTheAgentThatWaitedAnew(t *testing.T) {
	f := connectedWith(t, cliNew)
	f.inTerminal(t)
	if _, err := f.up(t, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.host.calls, []string{"end terminal", "stop", "start new"}) {
		t.Fatalf("calls %v", f.host.calls)
	}
}

func TestDownEndsATerminalAgentToo(t *testing.T) {
	f := connectedWith(t, cliNew)
	f.inTerminal(t)
	profile, err := f.control.Profile(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = f.control.Down(profile); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.host.calls, []string{"stop", "end terminal"}) {
		t.Fatalf("calls %v", f.host.calls)
	}
	if state := f.control.State(f.state); state.Running() || state.Wanted || state.Lifecycle.State != "stopped" {
		t.Fatalf("%+v", state)
	}
}

func TestUpWritesARegistrationOfAnEarlierVersionAgain(t *testing.T) {
	f := connectedWith(t, cliNew)
	stale := true
	former := outdated
	defer func() { outdated = former }()
	outdated = func(cfg service.Config) bool {
		if cfg != f.host.registered {
			t.Errorf("asked about %+v", cfg)
		}
		return stale
	}
	if _, err := f.up(t, UpOptions{Keep: true}); err != nil || len(f.host.calls) != 0 {
		t.Fatalf("an older command changed the registration of a newer one: %v %v", f.host.calls, err)
	}
	if _, err := f.up(t, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.host.calls, []string{"stop", "install new", "start new"}) {
		t.Fatalf("calls %v", f.host.calls)
	}
	stale, f.host.calls = false, nil
	if result, err := f.up(t, UpOptions{}); err != nil || !result.Already || len(f.host.calls) != 0 {
		t.Fatalf("%+v %v %v", result, err, f.host.calls)
	}
}
