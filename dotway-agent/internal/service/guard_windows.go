//go:build windows

package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Windows only starts the Agent when the person signs in. The guard is a second
// process of the same program that waits for the Agent and starts it again when
// it did not end on purpose, like Restart=on-failure of systemd and KeepAlive of
// launchd. It does nothing else. Each Agent brings its own guard.

const (
	guardCommand = "service-guard"
	// Commands before 2.0.0-rc.25 do not know the guard. They note a moment
	// after the Agent has gone that it was stopped.
	guardGrace  = 2 * time.Second
	guardSteady = 10 * time.Minute // after this a crash counts as the first one again
)

// guardDelay is the rest before the next start, so that an Agent that cannot
// run does not keep the computer busy.
func guardDelay(crashes int) time.Duration {
	delays := []time.Duration{0, 5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute}
	return delays[min(max(crashes, 0), len(delays)-1)]
}

// agentEnding is what is known once the Agent is gone.
type agentEnding struct {
	exitCode uint32
	failed   bool   // the Agent itself reported an error
	noted    uint32 // the Agent that runs or ran last, 0 if none is noted
}

// onPurpose tells whether the Agent pid was meant to end. An old command stops
// it with code 1 and removes the note.
func (e agentEnding) onPurpose(pid uint32) bool {
	switch {
	case e.exitCode == 0:
		return true
	case e.noted != 0 && e.noted != pid: // another one was started
		return true
	}
	return e.noted == 0 && e.exitCode == 1 && !e.failed
}

func readNote(name string) uint32 {
	key, err := registry.OpenKey(registry.CURRENT_USER, windowsConfigKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return 0
	}
	defer key.Close()
	value, _, err := key.GetIntegerValue(name)
	if err != nil || value > 1<<32-1 {
		return 0
	}
	return uint32(value)
}

// writeNote changes only a registration that exists.
func writeNote(name string, value uint32) {
	key, err := registry.OpenKey(registry.CURRENT_USER, windowsConfigKeyPath, registry.SET_VALUE)
	if err != nil {
		return
	}
	defer key.Close()
	if value == 0 {
		_ = key.DeleteValue(name)
		return
	}
	_ = key.SetDWordValue(name, value)
}

// startGuard is called by the Agent. Without a guard it works as before.
func startGuard(pid uint32) {
	cfg, err := installedConfig()
	if err != nil || !processMatches(pid, cfg.BinaryPath) {
		return // started by hand
	}
	command := exec.Command(cfg.BinaryPath, guardCommand, strconv.FormatUint(uint64(pid), 10))
	command.Dir = cfg.StateDir
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
	if command.Start() != nil {
		return
	}
	writeNote("GuardPID", uint32(command.Process.Pid))
	_ = command.Process.Release()
}

// stopGuard comes before the Agent is stopped on purpose.
func stopGuard(cfg Config) {
	pid := readNote("GuardPID")
	if pid == 0 {
		return
	}
	if processMatches(pid, cfg.BinaryPath) {
		if process, err := os.FindProcess(int(pid)); err == nil {
			_ = process.Kill()
		}
		for until := time.Now().Add(5 * time.Second); processMatches(pid, cfg.BinaryPath) && time.Now().Before(until); {
			time.Sleep(20 * time.Millisecond)
		}
	}
	writeNote("GuardPID", 0)
}

func guarded(cfg Config) bool {
	pid := readNote("GuardPID")
	return pid != 0 && processMatches(pid, cfg.BinaryPath)
}

func runGuard(args []string) error {
	hideConsoleWindow()
	if len(args) != 1 {
		return errors.New("the guard needs the Agent it waits for")
	}
	value, err := strconv.ParseUint(args[0], 10, 32)
	if err != nil {
		return err
	}
	pid := uint32(value)
	cfg, err := installedConfig()
	if err != nil {
		return err
	}
	// Open first, compare then: the handle keeps the number from being reused.
	agent, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(agent)
	if !processMatches(pid, cfg.BinaryPath) {
		return errors.New("this process is not the Agent")
	}
	defer func() {
		if readNote("GuardPID") == uint32(os.Getpid()) {
			writeNote("GuardPID", 0)
		}
	}()
	if _, err := windows.WaitForSingleObject(agent, windows.INFINITE); err != nil {
		return err
	}
	var ending agentEnding
	if err := windows.GetExitCodeProcess(agent, &ending.exitCode); err != nil {
		return err
	}
	over := func() bool {
		ending.noted, ending.failed = readNote("RunningPID"), readNote("FailedPID") == pid
		return ending.onPurpose(pid)
	}
	if ending.exitCode == 0 {
		return nil
	}
	time.Sleep(guardGrace)
	if over() {
		return nil
	}
	crashes := int(readNote("Crashes"))
	if last := time.Unix(int64(readNote("CrashedAt")), 0); time.Since(last) > guardSteady {
		crashes = 0
	}
	for until := time.Now().Add(guardDelay(crashes)); time.Now().Before(until); time.Sleep(200 * time.Millisecond) {
		if over() {
			return nil
		}
	}
	if cfg, err = installedConfig(); err != nil || over() {
		return nil // uninstalled or started meanwhile
	}
	writeNote("Crashes", uint32(crashes+1))
	writeNote("CrashedAt", uint32(time.Now().Unix()))
	if log, err := os.OpenFile(filepath.Join(cfg.StateDir, "agent.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintf(log, "dotway-guard %s state=restarting ended_pid=%d exit_code=%#x crashes=%d\n",
			time.Now().Format("2006/01/02 15:04:05"), pid, ending.exitCode, crashes+1)
		log.Close()
	}
	return startRegistered(cfg)
}
