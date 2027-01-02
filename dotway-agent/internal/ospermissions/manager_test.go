package ospermissions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

const (
	screen = computer.PermissionScreenRecording
	access = computer.PermissionAccessibility
)

// fakeMac is a macOS whose person answers with a script.
type fakeMac struct {
	mu        sync.Mutex
	now, held computer.SystemPermissions
	probeErr  error
	askErr    error
	calls     []string
	shown     []computer.BadgePrompt
	// person reacts to a badge. nil leaves it alone.
	person    func(f *fakeMac, badge *fakeBadge)
	restarted int
	dialog    bool // the system answers a request with its own dialog
}

type fakeBadge struct {
	decision  *computer.PromptDecision
	prompt    computer.BadgePrompt
	stop      chan struct{}
	stopOnce  sync.Once
	failed    atomic.Bool
	collapsed atomic.Bool
	closed    atomic.Bool
}

func (b *fakeBadge) Stopped() <-chan struct{} { return b.stop }
func (b *fakeBadge) Close() error             { b.closed.Store(true); return nil }
func (b *fakeBadge) Failed() bool             { return b.failed.Load() }
func (b *fakeBadge) CollapsePrompt(context.Context) error {
	if _, ok := b.decision.Result(); !ok {
		return errors.New("open question")
	}
	b.collapsed.Store(true)
	return nil
}
func (b *fakeBadge) press() { b.stopOnce.Do(func() { close(b.stop) }) }

func (f *fakeMac) Probe(context.Context) (computer.SystemPermissions, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now, f.probeErr
}
func (f *fakeMac) Held() (computer.SystemPermissions, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held, nil
}
func (f *fakeMac) note(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}
func (f *fakeMac) Request(_ context.Context, p computer.SystemPermission) (bool, error) {
	f.note("request " + string(p))
	return f.dialog, nil
}
func (f *fakeMac) Open(_ context.Context, p computer.SystemPermission) error {
	f.note("open " + string(p))
	return nil
}
func (f *fakeMac) Restart() error { f.mu.Lock(); defer f.mu.Unlock(); f.restarted++; return nil }
func (f *fakeMac) Ask(_ context.Context, _ string, _ *atomic.Bool, d *computer.PromptDecision) (computer.OwnQuestion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.askErr != nil {
		return nil, f.askErr
	}
	b := &fakeBadge{decision: d, prompt: d.Prompt(), stop: make(chan struct{})}
	f.shown = append(f.shown, b.prompt)
	if f.person != nil {
		go f.person(f, b)
	}
	return b, nil
}
func (f *fakeMac) grant(p computer.SystemPermission, on, usable bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p == screen {
		f.now.ScreenRecording, f.held.ScreenRecording = on, usable
	} else {
		f.now.Accessibility, f.held.Accessibility = on, usable
	}
}
func (f *fakeMac) log() ([]string, []string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var questions []string
	for _, p := range f.shown {
		questions = append(questions, p.Question)
	}
	return append([]string(nil), f.calls...), questions, f.restarted
}

func fast(m *Manager) *Manager {
	m.times = timing{tick: 2 * time.Millisecond, guiding: 4 * time.Millisecond, watched: 4 * time.Millisecond, idle: 8 * time.Millisecond,
		settle: time.Millisecond, retry: 5 * time.Millisecond, question: 3 * time.Second, resume: time.Minute, closing: time.Millisecond}
	return m
}

func start(t *testing.T, dir string, f *fakeMac) (*Manager, func()) {
	t.Helper()
	m := fast(New(dir, "2.0.0-test", f, t.Logf))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	var once sync.Once
	stop := func() { once.Do(func() { cancel(); <-done }) }
	t.Cleanup(stop)
	return m, stop
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("never happened: " + what)
}

func finished(dir string) func() bool {
	return func() bool { s, err := Read(dir); return err == nil && !s.Guide.FinishedAt.IsZero() }
}

func english() *atomic.Bool { return new(atomic.Bool) }

// Control setup opens automatically. Screen Recording follows only after a click. Pressing the button is not
// a permission: the badge stays until macOS says yes, and only then the next
// one comes.
func TestGuideWaitsForTheRealPermission(t *testing.T) {
	dir := t.TempDir()
	f := &fakeMac{person: func(f *fakeMac, b *fakeBadge) {
		if strings.HasPrefix(b.prompt.Question, "Let Dotway") {
			b.decision.SelectLocal(0)
		}
	}}
	m, _ := start(t, dir, f)
	time.Sleep(20 * time.Millisecond)
	if _, questions, _ := f.log(); len(questions) != 0 {
		t.Fatal("a question before the first connection")
	}
	m.Connected(english())
	until(t, "automatic control request", func() bool { _, q, _ := f.log(); return len(q) == 1 })
	time.Sleep(40 * time.Millisecond)
	calls, questions, _ := f.log()
	if len(questions) != 1 || !reflect.DeepEqual(calls, []string{"request accessibility", "open accessibility"}) {
		t.Fatalf("unexpected automatic request %q %q", questions, calls)
	}
	if s, _ := Read(dir); s.Items[1].Granted || !s.Items[1].Opened || !s.Guide.ControlRequested {
		t.Fatal(s)
	}
	f.grant(access, true, true)
	until(t, "screen", func() bool { _, q, _ := f.log(); return len(q) == 3 })
	f.grant(screen, true, true)
	until(t, "end", finished(dir))
	calls, questions, restarts := f.log()
	want := []string{"Accessibility: allow Dotway Agent for all apps", "Let Dotway see the screen?", "Turn on Dotway under Screen Recording"}
	if !reflect.DeepEqual(questions, want) || len(calls) != 4 || restarts != 0 {
		t.Fatalf("%q %q %d", questions, calls, restarts)
	}
}

// System Settings in front of the dialog of macOS hides it. macOS shows one at a
// time, so the next permission would get none and Dotway would be missing from
// its list.
func TestADialogOfTheSystemStaysInFront(t *testing.T) {
	dir := t.TempDir()
	f := &fakeMac{dialog: true, person: func(f *fakeMac, b *fakeBadge) {
		if strings.HasPrefix(b.prompt.Question, "Let Dotway") {
			b.decision.SelectLocal(0)
		}
	}}
	m, _ := start(t, dir, f)
	m.Connected(english())
	until(t, "control request", func() bool { c, _, _ := f.log(); return len(c) == 1 })
	f.grant(access, true, true)
	until(t, "screen request", func() bool { c, _, _ := f.log(); return len(c) == 2 })
	f.grant(screen, true, true)
	until(t, "end", finished(dir))
	if calls, _, _ := f.log(); !reflect.DeepEqual(calls, []string{"request accessibility", "request screen_recording"}) {
		t.Fatalf("%q", calls)
	}
}

func TestSkipXAndStop(t *testing.T) {
	for name, tc := range map[string]struct {
		person    func(*fakeMac, *fakeBadge)
		questions int
	}{
		"skip": {func(_ *fakeMac, b *fakeBadge) { b.decision.SelectLocal(1) }, 2},
		"x":    {func(_ *fakeMac, b *fakeBadge) { b.decision.DeclineLocal() }, 2},
		"stop": {func(_ *fakeMac, b *fakeBadge) { b.press() }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			f := &fakeMac{person: tc.person}
			m, stop := start(t, dir, f)
			m.Connected(english())
			until(t, "end", finished(dir))
			calls, questions, _ := f.log()
			s, _ := Read(dir)
			if len(questions) != tc.questions || len(calls) != 2 || !s.Items[0].Skipped || !s.Items[1].Skipped || s.Items[0].Granted {
				t.Fatalf("%q %q %+v", questions, calls, s.Items)
			}
			// Neither a reconnect nor a new start of the Agent asks again.
			m.Connected(english())
			time.Sleep(20 * time.Millisecond)
			stop()
			again, _ := start(t, dir, f)
			again.Connected(english())
			time.Sleep(30 * time.Millisecond)
			if _, questions, _ = f.log(); len(questions) != tc.questions {
				t.Fatalf("asked again: %q", questions)
			}
		})
	}
}

func TestNothingToAskWhenEverythingIsGranted(t *testing.T) {
	dir := t.TempDir()
	f := &fakeMac{}
	f.grant(screen, true, true)
	f.grant(access, true, true)
	m, _ := start(t, dir, f)
	m.Connected(english())
	until(t, "end", finished(dir))
	if _, questions, _ := f.log(); len(questions) != 0 {
		t.Fatalf("%q", questions)
	}
}

// macOS may end the Agent when a permission is turned on. The new process
// goes on with the next permission.
func TestGuideGoesOnAfterARestartOfTheAgent(t *testing.T) {
	dir := t.TempDir()
	f := &fakeMac{}
	m, stop := start(t, dir, f)
	m.Connected(english())
	until(t, "first badge", func() bool { _, q, _ := f.log(); return len(q) == 1 })
	stop()
	if finished(dir)() {
		t.Fatal("an ended Agent finished the guide")
	}
	f.grant(access, true, true)
	m, _ = start(t, dir, f)
	m.Connected(english())
	until(t, "screen", func() bool { _, q, _ := f.log(); return len(q) == 2 })
	if _, q, _ := f.log(); q[1] != "Let Dotway see the screen?" {
		t.Fatalf("%q", q)
	}
}

func TestInterruptedGuideDoesNotComeBackMuchLater(t *testing.T) {
	dir := t.TempDir()
	f := &fakeMac{}
	old := New(dir, "", f, t.Logf)
	if err := old.change(func(s *State) { s.Guide.StartedAt = time.Now().Add(-2 * time.Hour) }); err != nil {
		t.Fatal(err)
	}
	m, _ := start(t, dir, f)
	m.Connected(english())
	until(t, "end", finished(dir))
	if _, questions, _ := f.log(); len(questions) != 0 {
		t.Fatalf("%q", questions)
	}
}

// A granted permission that the running Agent cannot use yet is not hidden,
// and nothing restarts before the person agrees.
func TestRestartOnlyAfterThePersonAgrees(t *testing.T) {
	for _, agree := range []bool{true, false} {
		dir := t.TempDir()
		f := &fakeMac{person: func(f *fakeMac, b *fakeBadge) {
			if _, _, restarts := f.log(); restarts != 0 {
				panic("restarted before the question")
			}
			if agree {
				b.decision.SelectLocal(0)
			} else {
				b.decision.SelectLocal(1)
			}
		}}
		f.grant(screen, true, false)
		f.grant(access, true, true)
		m, _ := start(t, dir, f)
		m.Connected(english())
		until(t, "end", finished(dir))
		time.Sleep(10 * time.Millisecond)
		_, questions, restarts := f.log()
		s, _ := Read(dir)
		if len(questions) != 1 || questions[0] != "Restart the Agent to use the new permission?" || (restarts == 1) != agree || !s.Items[0].RestartRequired {
			t.Fatalf("agree=%v %q %d %+v", agree, questions, restarts, s.Items)
		}
	}
}

func TestRevokedPermissionShowsAndDoesNotAsk(t *testing.T) {
	dir := t.TempDir()
	f := &fakeMac{}
	f.grant(screen, true, true)
	f.grant(access, true, true)
	m, _ := start(t, dir, f)
	m.Connected(english())
	until(t, "end", finished(dir))
	f.mu.Lock()
	f.now.ScreenRecording = false // the running process still holds the old answer
	f.mu.Unlock()
	until(t, "revoked", func() bool { s, err := Read(dir); return err == nil && !s.Items[0].Granted && s.Items[1].Granted })
	m.Connected(english())
	time.Sleep(20 * time.Millisecond)
	if _, questions, _ := f.log(); len(questions) != 0 {
		t.Fatalf("%q", questions)
	}
}

func TestAskFromTheApp(t *testing.T) {
	dir := t.TempDir()
	f := &fakeMac{}
	if err := Ask(t.Context(), filepath.Join(dir, "none"), access); !errors.Is(err, ErrAgentSilent) {
		t.Fatal(err)
	}
	_, stop := start(t, dir, f)
	if err := Ask(t.Context(), dir, "full_disk_access"); err == nil {
		t.Fatal("unknown permission accepted")
	}
	if err := Ask(t.Context(), dir, access); err != nil {
		t.Fatal(err)
	}
	until(t, "settings", func() bool { c, _, _ := f.log(); return len(c) == 2 })
	if calls, _, _ := f.log(); !reflect.DeepEqual(calls, []string{"request accessibility", "open accessibility"}) {
		t.Fatalf("%q", calls)
	}
	// Granted already: only the list opens, macOS is not asked again.
	f.grant(access, true, true)
	until(t, "granted", func() bool { s, _ := Read(dir); return len(s.Items) == 2 && s.Items[1].Granted })
	if err := Ask(t.Context(), dir, access); err != nil {
		t.Fatal(err)
	}
	until(t, "settings again", func() bool { c, _, _ := f.log(); return len(c) == 3 })
	stop()
	// An old request does nothing when the Agent starts again.
	if err := writeJSON(filepath.Join(dir, requestFile), request{Schema: 1, ID: "0123456789abcdef", Permission: screen, At: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	start(t, dir, f)
	until(t, "old request seen", func() bool { s, _ := Read(dir); return s.LastRequest == "0123456789abcdef" })
	if calls, _, _ := f.log(); len(calls) != 3 {
		t.Fatalf("%q", calls)
	}
}

func TestNoAnswerIsNotAState(t *testing.T) {
	dir := t.TempDir()
	f := &fakeMac{probeErr: errors.New("no answer")}
	m, _ := start(t, dir, f)
	m.Connected(english())
	time.Sleep(30 * time.Millisecond)
	if _, questions, _ := f.log(); len(questions) != 0 {
		t.Fatal("asked without knowing the state")
	}
	if s, err := Read(dir); err == nil && !s.UpdatedAt.IsZero() {
		t.Fatalf("a failed probe looks like a state: %+v", s)
	}
}

func TestBadgeThatCannotBeShownIsNotASkip(t *testing.T) {
	dir := t.TempDir()
	f := &fakeMac{askErr: errors.New("no console session")}
	m, _ := start(t, dir, f)
	m.Connected(english())
	time.Sleep(30 * time.Millisecond)
	if s, _ := Read(dir); s.Items[0].Skipped || !s.Guide.FinishedAt.IsZero() {
		t.Fatalf("%+v", s)
	}
	f.mu.Lock()
	f.askErr = nil
	f.mu.Unlock()
	until(t, "badge", func() bool { _, q, _ := f.log(); return len(q) == 1 })
}

func TestWatchAndFiles(t *testing.T) {
	dir := t.TempDir()
	m := New(dir, "", &fakeMac{}, t.Logf)
	if m.every() != normal.idle {
		t.Fatal("looks often without a reason")
	}
	for range 2 {
		if err := Watch(dir); err != nil {
			t.Fatal(err)
		}
		if m.every() != normal.watched {
			t.Fatal("watch has no effect")
		}
	}
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(`{"schema":1,"items":[{"id":"other"},{"id":"accessibility"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir); err == nil {
		t.Fatal("foreign state accepted")
	}
}

// macOS 27.3: the person chose single apps. That is a permission, and it can
// become a wider or a narrower one while the Agent runs.
func TestPermissionForChosenApps(t *testing.T) {
	dir := t.TempDir()
	f := &fakeMac{}
	m := fast(New(dir, "2.0.0-test", f, t.Logf))
	see := func(scope computer.ControlScope) Item {
		t.Helper()
		f.now.Accessibility, f.now.ControlScope, f.now.ControlSetting = scope != computer.ControlNone, scope, computer.SettingProtectionOverride
		f.held = f.now
		if _, err := m.look(t.Context()); err != nil {
			t.Fatal(err)
		}
		state, err := Read(dir)
		if err != nil {
			t.Fatal(err)
		}
		if state.Items[0].Setting != "" || state.Items[0].Limited {
			t.Fatalf("Screen Recording got the page of another permission: %+v", state.Items[0])
		}
		return state.Items[1]
	}
	for _, tc := range []struct {
		scope            computer.ControlScope
		granted, limited bool
	}{
		{computer.ControlNone, false, false}, {computer.ControlChosenApps, true, true}, {computer.ControlAllApps, true, false},
		{computer.ControlChosenApps, true, true}, {computer.ControlNone, false, false},
	} {
		if item := see(tc.scope); item.Granted != tc.granted || item.Limited != tc.limited || item.RestartRequired || item.Setting != computer.SettingProtectionOverride {
			t.Errorf("%s: %+v", tc.scope, item)
		}
	}
	opened := permissionPrompt(access, computer.SettingProtectionOverride, true, false).Question
	if opened != "Add Dotway Agent (+). Choose some or all apps." {
		t.Errorf("old steps on a new macOS: %q", opened)
	}
	if permissionPrompt(screen, computer.SettingProtectionOverride, true, false).Question != "Turn on Dotway under Screen Recording" {
		t.Error("Screen Recording has the same page as before")
	}
}

// Every question must fit the badge of all systems, in both languages.
func TestQuestionsFitTheBadge(t *testing.T) {
	for _, vietnamese := range []bool{true, false} {
		prompts := []computer.BadgePrompt{restartPrompt(vietnamese)}
		for _, id := range Order {
			for _, setting := range []computer.ControlSetting{"", computer.SettingAccessibility, computer.SettingDeviceControl, computer.SettingProtectionOverride} {
				prompts = append(prompts, permissionPrompt(id, setting, false, vietnamese), permissionPrompt(id, setting, true, vietnamese))
			}
		}
		for _, p := range prompts {
			if err := computer.CheckQuestion(p); err != nil {
				t.Errorf("%q: %v", p.Question, err)
			}
		}
	}
}

func TestScopeChangeNeedsRestartUntilHeldMatches(t *testing.T) {
	f := &fakeMac{}
	f.grant(access, true, true)
	m := fast(New(t.TempDir(), "test", f, t.Logf))
	for _, tc := range []struct {
		now, held computer.ControlScope
		restart   bool
	}{
		{computer.ControlAllApps, computer.ControlChosenApps, true},
		{computer.ControlAllApps, computer.ControlAllApps, false},
		{computer.ControlChosenApps, computer.ControlAllApps, true},
		{computer.ControlChosenApps, computer.ControlChosenApps, false},
	} {
		f.now.ControlScope, f.held.ControlScope = tc.now, tc.held
		s, err := m.look(t.Context())
		if err != nil || s.item(access).RestartRequired != tc.restart {
			t.Fatalf("%+v %v %v", tc, s, err)
		}
	}
}
func TestFirstConnectionNeverPromotesChosenApps(t *testing.T) {
	dir := t.TempDir()
	f := &fakeMac{}
	f.grant(screen, true, true)
	f.grant(access, true, true)
	f.now.ControlScope, f.held.ControlScope = computer.ControlChosenApps, computer.ControlChosenApps
	m, stop := start(t, dir, f)
	m.Connected(english())
	until(t, "finished", finished(dir))
	stop()
	f.grant(access, false, false)
	m, stop = start(t, dir, f)
	m.Connected(english())
	until(t, "revoked", func() bool { s, e := Read(dir); return e == nil && !s.item(access).Granted })
	stop()
	if calls, qs, _ := f.log(); len(calls)+len(qs) != 0 {
		t.Fatalf("asked for more: %q %q", calls, qs)
	}
}
func TestFirstRequestSurvivesInterruption(t *testing.T) {
	dir := t.TempDir()
	f := &fakeMac{}
	for attempt := 1; attempt <= 2; attempt++ {
		m, stop := start(t, dir, f)
		m.Connected(english())
		until(t, "waiting", func() bool { _, q, _ := f.log(); return len(q) == attempt })
		stop()
	}
	if calls, _, _ := f.log(); !reflect.DeepEqual(calls, []string{"request accessibility", "open accessibility"}) {
		t.Fatal(calls)
	}
}
