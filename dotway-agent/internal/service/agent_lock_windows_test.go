//go:build windows

package service

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

// These tests run real processes: this program plays the Agent and its guard,
// with a registration of its own.
const testKeyEnv = "DOTWAY_TEST_AGENT_KEY"

func TestMain(m *testing.M) {
	if key := os.Getenv(testKeyEnv); key != "" && len(os.Args) > 1 {
		windowsConfigKeyPath, agentLockPatience = key, time.Second
		var err error
		switch os.Args[1] {
		case "service-run":
			err = RunManaged(os.Args[3], func(ctx context.Context) error {
				_ = os.WriteFile(filepath.Join(os.Args[3], "agent-"+strconv.Itoa(os.Getpid())), nil, 0o600)
				<-ctx.Done()
				return nil
			})
		case guardCommand:
			err = RunGuard(os.Args[2:])
		}
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func testRegistration(t *testing.T) Config {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	former := windowsConfigKeyPath
	windowsConfigKeyPath = `Software\Dotway\AgentTest` + strconv.Itoa(os.Getpid())
	t.Setenv(testKeyEnv, windowsConfigKeyPath)
	cfg := Config{BinaryPath: exe, StateDir: t.TempDir(), ServerURL: "https://example.test"}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, windowsConfigKeyPath, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer key.Close()
	for name, value := range map[string]string{"BinaryPath": exe, "StateDir": cfg.StateDir, "ServerURL": cfg.ServerURL} {
		if err := key.SetStringValue(name, value); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
		_ = registry.DeleteKey(registry.CURRENT_USER, windowsConfigKeyPath)
		windowsConfigKeyPath = former
	})
	return cfg
}

// workingAgents are those that got as far as to work.
func workingAgents(t *testing.T, cfg Config) (pids []uint32) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(cfg.StateDir, "agent-*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		pid, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(file), "agent-"))
		if err == nil && processMatches(uint32(pid), cfg.BinaryPath) {
			pids = append(pids, uint32(pid))
		}
	}
	return pids
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for until := time.Now().Add(15 * time.Second); !done(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("not within 15 s: " + what)
		}
	}
}

func waitForAgent(t *testing.T, cfg Config, not uint32) (pid uint32) {
	t.Helper()
	waitFor(t, "one Agent works and is noted", func() bool {
		pids := workingAgents(t, cfg)
		if len(pids) != 1 || pids[0] == not {
			return false
		}
		pid = pids[0]
		noted, err := readRunningPID()
		return err == nil && noted == pid
	})
	return pid
}

func TestSecondAgentLeaves(t *testing.T) {
	cfg := testRegistration(t)
	if err := startRegistered(cfg); err != nil {
		t.Fatal(err)
	}
	first := waitForAgent(t, cfg, 0)
	guard := readNote("GuardPID")

	// Windows starts the Run entry a second time.
	second := exec.Command(cfg.BinaryPath, cfg.ServiceArgs()...)
	out, err := second.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "another_agent_runs pid="+strconv.Itoa(int(first))) {
		t.Fatalf("%v: %s", err, out)
	}
	// The App starts it, and its note would hide the one that works.
	if err := startRegistered(cfg); err != nil {
		t.Fatal(err)
	}
	if noted, _ := readRunningPID(); noted == first {
		t.Fatal("the test did not start a second one")
	}
	if pid := waitForAgent(t, cfg, 0); pid != first {
		t.Fatalf("%d works instead of %d", pid, first)
	}
	if readNote("GuardPID") != guard || !guarded(cfg) {
		t.Error("the second Agent brought a guard")
	}
	// Nor does a lost note start one.
	writeNote("RunningPID", 0)
	if err := start(); err != nil {
		t.Fatal(err)
	}
	if pid, err := readRunningPID(); err != nil || pid != first {
		t.Fatalf("noted %d instead of %d: %v", pid, first, err)
	}

	// The end of a process gives the lock back, so the guard can do its work.
	process, err := os.FindProcess(int(first))
	if err != nil || process.Kill() != nil {
		t.Fatal(err)
	}
	third := waitForAgent(t, cfg, first)

	// Stop means the Agent that works, whatever is noted.
	writeNote("RunningPID", 0)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(guardGrace + time.Second)
	if pids := workingAgents(t, cfg); len(pids) != 0 {
		t.Fatalf("%v still work after stop, %d was stopped", pids, third)
	}
}

func TestTwoAgentsAtTheSameMoment(t *testing.T) {
	cfg := testRegistration(t)
	for range 5 {
		var run []*exec.Cmd
		for range 2 {
			command := exec.Command(cfg.BinaryPath, cfg.ServiceArgs()...)
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			run = append(run, command)
		}
		left := make(chan error, 2)
		for _, command := range run {
			go func() { left <- command.Wait() }()
		}
		select {
		case err := <-left:
			if err != nil {
				t.Fatalf("the second one did not leave cleanly: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("both stayed")
		}
		waitForAgent(t, cfg, 0)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		<-left
	}
}

func TestAgentLockWithoutAnAgent(t *testing.T) {
	cfg := Config{BinaryPath: `C:\dotway-agent.exe`, StateDir: filepath.Join(t.TempDir(), "new")}
	if pid := agentHolding(cfg); pid != 0 {
		t.Fatalf("%d holds a folder that does not exist", pid)
	}
	unlock, other := lockAgent(cfg.StateDir, 0)
	if other != 0 {
		t.Fatal(other)
	}
	if _, other = lockAgent(cfg.StateDir, 0); other != uint32(os.Getpid()) {
		t.Fatalf("%d instead of this process", other)
	}
	if pid := agentHolding(cfg); pid != 0 {
		t.Fatalf("%d is not the program of the registration", pid)
	}
	unlock()
	if unlock, other = lockAgent(cfg.StateDir, 0); other != 0 {
		t.Fatal("the lock was not given back")
	}
	unlock()
}
