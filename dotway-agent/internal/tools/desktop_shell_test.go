package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

// shellFixture is a desktop whose shell may be used, like on Windows.
type shellFixture struct {
	*scopedFixture
	after map[string]computer.Window // window in front after this shortcut
	open  map[string]computer.Window // window of a system program
	there error                      // what activating an open program answers
}

func (f *shellFixture) ControlsShell() bool { return true }

func (f *shellFixture) Key(ctx context.Context, chord computer.KeyChord) error {
	err := f.scopedFixture.Key(ctx, chord)
	if next, ok := f.after[chord.String()]; ok && err == nil {
		f.window = next
	}
	return err
}

func (f *shellFixture) OpenSystem(_ context.Context, name string, allow func(string) bool) (string, error) {
	w, ok := f.open[strings.ToLower(name)]
	if !ok {
		return "", computer.ErrAppNotFound
	}
	if !allow(w.ScopeID) {
		return "", computer.ErrScopeDenied
	}
	f.window = w
	return w.ScopeID, nil
}

// Only OpenSystem knows the programs of these tests.
func (f *shellFixture) ActivateScoped(context.Context, computer.AppTarget, func(computer.Window) error) (computer.Window, error) {
	if f.there != nil {
		return computer.Window{}, f.there
	}
	return computer.Window{}, computer.ErrAppNotFound
}

func (f *shellFixture) OpenScoped(context.Context, string, func(string) bool) (string, error) {
	return "", computer.ErrAppNotFound
}

func shellWindow(process, title, id string) computer.Window {
	return computer.Window{Bounds: computer.Bounds{Width: 800, Height: 600}, Title: title, ProcessName: process,
		ScopeID: strings.Repeat(id, 32), WindowID: strings.Repeat(id, 32), RootOwnerID: strings.Repeat(id, 32), Controllable: true}
}

func newShellFixture() (*visionRuntime, *shellFixture, *fakeGrants) {
	v, f, grants := newScopedFixture()
	shell := &shellFixture{scopedFixture: f, after: map[string]computer.Window{}, open: map[string]computer.Window{}}
	v.backend = shell
	grants.granted[f.window.ScopeID] = true
	return v, shell, grants
}

func TestWindowsShortcutsReachTheShellAndTheBatchGoesOn(t *testing.T) {
	previous := shortcutPlatform
	shortcutPlatform = "windows"
	t.Cleanup(func() { shortcutPlatform = previous })
	v, f, grants := newShellFixture()
	run := shellWindow("explorer.exe", "Run", "a")
	grants.granted[run.ScopeID] = true
	f.after["meta+r"] = run
	_, state, receipts := runV2(t, v, v2Args(
		map[string]any{"type": "key", "keys": "win+r"},
		map[string]any{"type": "type", "text": "notepad"}))
	if state["status"] != "ready" || receipts[0]["followed_window"] != true {
		t.Fatalf("Run did not take over: %#v", state)
	}

	// Sign-in, Dotway itself and the like still stop everything, with the reason.
	v, f, _ = newShellFixture()
	f.after["meta+r"] = computer.Window{Bounds: run.Bounds, WindowID: strings.Repeat("b", 32), ProcessName: "consent.exe", Refusal: computer.RefusedSignIn}
	_, state, receipts = runV2(t, v, v2Args(
		map[string]any{"type": "key", "keys": "win+r"},
		map[string]any{"type": "type", "text": "secret"}))
	refused, _ := receipts[0]["window_refused"].(map[string]any)
	if state["code"] != "UNCONTROLLABLE_WINDOW" || refused["reason"] != computer.RefusedSignIn || receipts[1]["phase"] != phaseSkipped {
		t.Fatalf("a protected window was followed: %#v", state)
	}

	// Elsewhere the shell stays out of reach.
	v, plain, grants := newScopedFixture()
	grants.granted[plain.window.ScopeID] = true
	if _, state, _ = runV2(t, v, v2Args(map[string]any{"type": "key", "keys": "win+r"})); state["code"] != "SCOPE_DENIED" || len(plain.events) != 0 {
		t.Fatalf("shortcut sent without a shell to control: %#v", state)
	}
}

func TestOpenFindsProgramsOfTheSystem(t *testing.T) {
	v, f, grants := newShellFixture()
	cmd := shellWindow("cmd.exe", "Command Prompt", "c")
	f.open["cmd"] = cmd
	if _, state, _ := runV2(t, v, v2Args(map[string]any{"type": "open", "app": "cmd"})); state["code"] != "SCOPE_DENIED" {
		t.Fatalf("opened without the grant: %#v", state)
	}
	grants.granted[cmd.ScopeID] = true
	_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "open", "app": "cmd"}, map[string]any{"type": "type", "text": "dir"}))
	if state["status"] != "ready" || receipts[0]["effect_dispatched"] != true {
		t.Fatalf("cmd did not open: %#v", state)
	}
	if _, state, _ = runV2(t, v, v2Args(map[string]any{"type": "open", "app": "no such program"})); state["code"] != "APP_NOT_FOUND" {
		t.Fatalf("%#v", state)
	}
}

// The owner had a Command Prompt open as administrator (on a Windows PC, 26 December
// 2026). Dotway cannot use that one, but it can open its own.
func TestOpenStartsItsOwnPromptBesideOneOfTheAdministrator(t *testing.T) {
	for _, c := range []struct {
		app, reason string
		opens       bool
	}{
		{"cmd", computer.RefusedAdministrator, true},
		{"cmd", computer.RefusedSystem, true},
		{"cmd", computer.RefusedOtherUser, false},
		{"taskmgr", computer.RefusedAdministrator, false},
	} {
		v, f, grants := newShellFixture()
		w := shellWindow(c.app+".exe", c.app, "d")
		f.open[c.app], grants.granted[w.ScopeID] = w, true
		f.there = &computer.WindowRefusedError{Reason: c.reason, Process: c.app + ".exe"}
		_, state, _ := runV2(t, v, v2Args(map[string]any{"type": "open", "app": c.app}))
		if opened := state["status"] == "ready"; opened != c.opens || !opened && state["code"] != "UNCONTROLLABLE_WINDOW" {
			t.Fatalf("%s %s: %#v", c.app, c.reason, state)
		}
	}
}

func TestRefusedWindowSaysWhy(t *testing.T) {
	for _, reason := range []string{computer.RefusedDotway, computer.RefusedSignIn, computer.RefusedPasswordManager,
		computer.RefusedAdministrator, computer.RefusedOtherUser, computer.RefusedUnidentified} {
		v, f, grants := newScopedFixture()
		grants.granted[f.window.ScopeID] = true
		f.window.Controllable, f.window.Refusal, f.window.ProcessName = false, reason, "some.exe"
		_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "key", "keys": "a"}))
		refused, _ := receipts[0]["window_refused"].(map[string]any)
		message, _ := receipts[0]["message"].(string)
		if state["code"] != "UNCONTROLLABLE_WINDOW" || refused["reason"] != reason || !strings.Contains(message, "some.exe") || len(f.events) != 0 {
			t.Fatalf("%s: %#v", reason, state)
		}
		if err := computer.Refused(f.window); !errors.Is(err, computer.ErrUncontrollableWindow) {
			t.Fatal(err)
		}
	}
}

func TestLiteralNewlineIsALineBreakThatSendsNothing(t *testing.T) {
	want := []typeSegment{{text: "one"}, {key: "enter", mods: computer.ModShift}, {text: "two"}, {key: "enter", mods: computer.ModShift}, {text: "three"}}
	got := splitTypeSegments("one\r\ntwo\nthree", "literal", "key", "none")
	if len(got) != len(want) {
		t.Fatalf("%#v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%d: %#v", i, got[i])
		}
	}
}

func TestTaskLabelComesOnlyFromTheRequest(t *testing.T) {
	use := func(steps ...any) map[string]any { return map[string]any{"actions": steps} }
	step := func(kind string, more ...string) map[string]any {
		m := map[string]any{"type": kind}
		for i := 0; i+1 < len(more); i += 2 {
			m[more[i]] = more[i+1]
		}
		return m
	}
	for _, c := range []struct {
		name string
		args map[string]any
		vi   bool
		want string
	}{
		{"desktop.use", use(step("open", "app", "Microsoft Edge"), step("type", "text", "secret")), true, "Mở Microsoft Edge"},
		{"desktop.use", use(step("click", "text", "Account of Jane"), step("type", "text", "secret")), true, "Nhập nội dung"},
		{"desktop.use", use(step("click", "text", "Account of Jane")), false, "Clicking"},
		{"desktop.use", use(step("list_windows")), true, ""},
		{"desktop.use", use(step("open", "app", "a\u202eb")), true, ""},
		{"screen.capture", nil, true, ""},
	} {
		if got := taskLabel(c.name, c.args, c.vi); got != c.want {
			t.Errorf("%s %v: %q, want %q", c.name, c.args, got, c.want)
		}
	}
}

func TestTaskTitleOfACallStaysWithItsConversation(t *testing.T) {
	reg := NewTaskContextRegistry()
	a := engine.ExecutionMeta{Actor: "owner", DeviceID: "pc", SessionID: "a", TaskTitle: "Tạo đơn hàng"}
	b := engine.ExecutionMeta{Actor: "owner", DeviceID: "pc", SessionID: "b"}
	reg.Remember(a)
	first := newTaskContextLeaseFixture()
	reg.Activate(t.Context(), a, first, "Nhập nội dung")
	if first.lastTitle() != "Tạo đơn hàng" {
		t.Fatalf("%q", first.lastTitle())
	}
	// A pause or a failed call ends the presentation, not the task.
	reg.RetireLease(first, "call_finished")
	second := newTaskContextLeaseFixture()
	a.TaskTitle = ""
	reg.Activate(t.Context(), a, second, "Bấm chuột")
	if second.lastTitle() != "Tạo đơn hàng" {
		t.Fatalf("title lost: %q", second.lastTitle())
	}
	// Another conversation never sees it and gets its own step.
	third := newTaskContextLeaseFixture()
	reg.Activate(t.Context(), b, third, "Bấm chuột")
	if third.lastTitle() != "Bấm chuột" || reg.Title(b) != "" {
		t.Fatalf("%q", third.lastTitle())
	}
	// Stop forgets everything.
	reg.RetireAll("local_stop")
	if reg.Title(a) != "" {
		t.Fatal("title survived Stop")
	}
	long := engine.ExecutionMeta{Actor: "owner", DeviceID: "pc", SessionID: "c", TaskTitle: strings.Repeat("việc ", 40)}
	reg.Remember(long)
	if got := []rune(reg.Title(long)); len(got) == 0 || len(got) > 64 {
		t.Fatalf("%d characters", len(got))
	}
}
