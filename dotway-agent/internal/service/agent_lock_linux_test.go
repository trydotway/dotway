//go:build linux

package service

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Another Agent has to be another process: this test program plays it.
func TestMain(m *testing.M) {
	if dir := os.Getenv("DOTWAY_TEST_AGENT"); dir != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		release, other := HoldAgent(ctx, dir)
		if other != nil {
			os.Exit(3)
		}
		_ = os.WriteFile(filepath.Join(dir, "works"), nil, 0o600)
		<-ctx.Done()
		release()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func startTerminalAgent(t *testing.T, dir string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "DOTWAY_TEST_AGENT="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "works")); err == nil {
			return cmd
		}
		if time.Now().After(end) {
			t.Fatal("the other Agent did not start")
		}
	}
}

func TestOneAgentForAProfile(t *testing.T) {
	dir := t.TempDir()
	if _, ok := WorkingAgent(dir); ok {
		t.Fatal("an Agent before any started")
	}
	other := startTerminalAgent(t, dir)
	process, ok := WorkingAgent(dir)
	if !ok || process.PID != other.Process.Pid || process.Background {
		t.Fatalf("%+v %v", process, ok)
	}
	info, err := os.Stat(filepath.Join(dir, agentLockName))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
	// A second one in a terminal leaves and names the first.
	release, held := holdAgent(t.Context(), dir, agentTerminal, 0)
	release()
	if held == nil || held.PID != other.Process.Pid {
		t.Fatalf("%+v", held)
	}

	// The background one waits, and works as soon as the other is gone,
	// whatever way it ended.
	poll := agentLockPoll
	agentLockPoll = 20 * time.Millisecond
	defer func() { agentLockPoll = poll }()
	started := make(chan func())
	go func() {
		release, _ := holdAgent(t.Context(), dir, agentBackground, -1)
		started <- release
	}()
	select {
	case <-started:
		t.Fatal("two Agents at the same time")
	case <-time.After(200 * time.Millisecond):
	}
	_ = other.Process.Kill()
	_, _ = other.Process.Wait()
	select {
	case release = <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("the background Agent did not take over")
	}
	if process, ok := WorkingAgent(dir); !ok || !process.Background || process.PID != os.Getpid() {
		t.Fatalf("%+v %v", process, ok)
	}
	release()
	if _, ok := WorkingAgent(dir); ok {
		t.Fatal("the lock outlives its Agent")
	}
}

func TestLookingDoesNotDisturbAnAgentThatStarts(t *testing.T) {
	dir := t.TempDir()
	release, _ := holdAgent(t.Context(), dir, agentTerminal, 0)
	release()
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				_, _ = WorkingAgent(dir)
			}
		}
	}()
	defer close(stop)
	for range 300 {
		release, other := holdAgent(t.Context(), dir, agentTerminal, 0)
		release()
		if other != nil {
			t.Fatalf("a look counted as an Agent: %+v", other)
		}
	}
}

func TestEndAgentInATerminal(t *testing.T) {
	dir := t.TempDir()
	if err := EndAgent(t.Context(), dir); err != nil {
		t.Fatal("nothing to end:", err)
	}
	other := startTerminalAgent(t, dir)
	go func() { _, _ = other.Process.Wait() }()
	if err := EndAgent(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if _, ok := WorkingAgent(dir); ok {
		t.Fatal("still there")
	}

	// A number that belongs to somebody else is never signalled.
	release, _ := holdAgent(t.Context(), dir, agentTerminal, 0)
	defer release()
	if err := os.WriteFile(filepath.Join(dir, agentLockName), []byte("1 terminal\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EndAgent(t.Context(), dir); err == nil {
		t.Fatal("process 1 was taken for an Agent")
	}
}

func TestBackgroundAgentWaitsInSilence(t *testing.T) {
	dir := t.TempDir()
	release, _ := holdAgent(t.Context(), dir, agentTerminal, 0)
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	err := runManagedWithNotify(dir, func(context.Context) error { t.Error("ran beside another Agent"); return nil },
		func(context.Context, ...os.Signal) (context.Context, context.CancelFunc) { return ctx, func() {} })
	if err != nil {
		t.Fatal(err) // systemd must not start it again
	}
}

// The systemd of a user gives a private /tmp only inside of a user namespace,
// and Ubuntu then takes the root folder away from the Agent.
func TestUserUnitNeedsNoNamespace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, name := range serviceSettings {
		t.Setenv(name, "")
	}
	cfg := Config{BinaryPath: "/usr/local/bin/dotway", StateDir: "/home/user/.config/dotway/agent", ServerURL: "https://mcp.trydotway.com"}
	unit := string(renderSystemd(cfg))
	for _, option := range []string{"Private", "Protect", "ReadOnly", "ReadWrite", "Inaccessible", "Bind", "Temporary", "RootDirectory", "MountFlags", "RestrictNamespaces", "UMask", "Environment="} {
		if strings.Contains(unit, "\n"+option) {
			t.Errorf("%s in the unit of a user:\n%s", option, unit)
		}
	}
	if got, err := parseSystemdRegistration(unit); err != nil || got != cfg {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestUnitKeepsTheSettingsOfThePerson(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range serviceSettings {
		t.Setenv(name, "")
	}
	t.Setenv("DOTWAY_HOME", `/home/user/my "dotway" 100%`)
	cfg := Config{BinaryPath: "/usr/local/bin/dotway", StateDir: "/state", ServerURL: "https://mcp.trydotway.com"}
	for _, name := range buildSettings {
		t.Setenv(name, "1")
	}
	unit := string(renderSystemd(cfg))
	env := unitEnvironment(unit)
	if env["DOTWAY_HOME"] != `/home/user/my "dotway" 100%` || len(env) != len(serviceSettings) {
		t.Fatalf("%v from\n%s", env, unit)
	}
	if got, err := parseSystemdRegistration(unit); err != nil || got != cfg {
		t.Fatalf("%+v %v", got, err)
	}
	// Registered again from a terminal that does not have them.
	path, err := userUnitPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(path, []byte(unit), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range serviceSettings {
		t.Setenv(name, "")
	}
	if again := string(renderSystemd(cfg)); again != unit {
		t.Fatalf("the settings changed:\n%s", again)
	}
	// Nothing that systemd would read as more than a value.
	t.Setenv("DOTWAY_HOME", "/home/a\nExecStart=/bin/sh")
	if unit := string(renderSystemd(cfg)); strings.Contains(unit, "/bin/sh") {
		t.Fatal(unit)
	}
}

func TestBackgroundAgentFollowsTheDesktop(t *testing.T) {
	for _, name := range desktopNames {
		t.Setenv(name, "")
		_ = os.Unsetenv(name)
	}
	poll, startPoll, wait := desktopPoll, desktopStartPoll, desktopStartWait
	ask, session, again := managerEnvironment, graphicalSession, execAgain
	defer func() {
		desktopPoll, desktopStartPoll, desktopStartWait = poll, startPoll, wait
		managerEnvironment, graphicalSession, execAgain = ask, session, again
	}()
	desktopPoll, desktopStartPoll, desktopStartWait = 10*time.Millisecond, 10*time.Millisecond, 300*time.Millisecond
	gnome := map[string]string{"WAYLAND_DISPLAY": "wayland-0", "XDG_SESSION_TYPE": "wayland", "XAUTHORITY": "/run/user/1000/.one"}
	var env []string
	execAgain = func(_ string, _, next []string) error { env = next; return nil }
	untilCancelled := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

	// A server: it runs at once, and nothing starts it again.
	managerEnvironment = func(context.Context) (map[string]string, error) { return map[string]string{}, nil }
	graphicalSession = func(context.Context) bool { return false }
	begin := time.Now()
	if err := withDesktop(t.Context(), func(context.Context) error { return nil }); err != nil || time.Since(begin) > 100*time.Millisecond || env != nil {
		t.Fatalf("%v after %s, %v", err, time.Since(begin), env)
	}

	// Signed in a moment ago: the desktop names its display while Dotway waits.
	graphicalSession = func(context.Context) bool { return true }
	asked := 0
	managerEnvironment = func(context.Context) (map[string]string, error) {
		if asked++; asked > 4 {
			return gnome, nil
		}
		return map[string]string{}, nil
	}
	if err := withDesktop(t.Context(), func(context.Context) error { t.Error("ran without the display"); return nil }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(env, "\n"), "WAYLAND_DISPLAY=wayland-0") {
		t.Fatalf("%q", env)
	}

	// The same values: no reason to start again.
	env = nil
	for name, value := range gnome {
		t.Setenv(name, value)
	}
	managerEnvironment = func(context.Context) (map[string]string, error) { return gnome, nil }
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	if err := withDesktop(ctx, untilCancelled); err == nil || env != nil {
		t.Fatalf("%v %v", err, env)
	}
	cancel()

	// Signed out: it works on. Signed in again: other values.
	now := map[string]string{}
	next := map[string]string{"WAYLAND_DISPLAY": "wayland-0", "XDG_SESSION_TYPE": "wayland", "XAUTHORITY": "/run/user/1000/.two"}
	at := time.Now().Add(80 * time.Millisecond)
	managerEnvironment = func(context.Context) (map[string]string, error) {
		if time.Now().After(at) {
			return next, nil
		}
		return now, nil
	}
	ended := false
	if err := withDesktop(t.Context(), func(ctx context.Context) error { <-ctx.Done(); ended = true; return ctx.Err() }); err != nil {
		t.Fatal(err)
	}
	if !ended || strings.Count(strings.Join(env, "\n"), "XAUTHORITY=") != 1 || !strings.Contains(strings.Join(env, "\n"), "XAUTHORITY=/run/user/1000/.two") {
		t.Fatalf("ended %v, %q", ended, env)
	}
}

// Needs the systemd of a signed-in user, so it runs only where it is asked for.
func TestNativeDesktopOfThisUser(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_SYSTEMD_TEST") != "1" {
		t.Skip("needs a systemd user session")
	}
	now, err := readManagerEnvironment(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%q", now)
	if !hasDisplay(now) || !userGraphicalSession(t.Context()) {
		t.Fatal("the desktop of this user was not found")
	}
	// As systemd starts the Agent before the desktop.
	for _, name := range desktopNames {
		t.Setenv(name, "")
		_ = os.Unsetenv(name)
	}
	var env []string
	again := execAgain
	defer func() { execAgain = again }()
	execAgain = func(_ string, _, next []string) error { env = next; return nil }
	if err := withDesktop(t.Context(), func(context.Context) error { t.Error("ran without the display"); return nil }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(env, "\n"), "WAYLAND_DISPLAY="+now["WAYLAND_DISPLAY"]) {
		t.Fatalf("%q", env)
	}
}

func TestOutdatedRegistration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, name := range serviceSettings {
		t.Setenv(name, "")
	}
	cfg := Config{BinaryPath: "/usr/local/bin/dotway", StateDir: "/state", ServerURL: "https://mcp.trydotway.com"}
	if Outdated(cfg) {
		t.Fatal("nothing is registered yet")
	}
	path, err := userUnitPath()
	if err != nil {
		t.Fatal(err)
	}
	unit := string(renderSystemd(cfg))
	for text, want := range map[string]bool{
		unit: false,
		strings.Replace(unit, "NoNewPrivileges=true\n", "NoNewPrivileges=true\nPrivateTmp=true\nUMask=0077\n", 1): true, // up to RC32 QA5
	} {
		if err := atomicWrite(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if Outdated(cfg) != want {
			t.Errorf("want %v for\n%s", want, text)
		}
	}
}
