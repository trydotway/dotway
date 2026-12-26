//go:build windows

package service

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// When a person signs in, Windows starts the Agent from its Run entry and the
// App starts it as well, because it sees none yet. Two Agents with one identity
// push each other off the Gateway for ever. So the Agent that comes first holds
// a lock on its state folder as long as it lives, whatever way it ends, and
// writes its number into the file. Any other one leaves without a guard.

const agentLockName = "agent.lock"

// agentLockPatience covers an Agent that is just ending, and lets the command
// that started this one write its note first, see noteHolder.
var agentLockPatience = 5 * time.Second

// The lock lies far behind the number, which others have to read.
func agentLockRegion() *windows.Overlapped { return &windows.Overlapped{OffsetHigh: 1} }

func tryAgentLock(file *os.File) (held bool, err error) {
	err = windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, agentLockRegion())
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return true, nil
	}
	return false, err
}

func readAgentLock(file *os.File) uint32 {
	text, err := io.ReadAll(io.NewSectionReader(file, 0, 16))
	if err != nil {
		return 0
	}
	pid, _ := strconv.ParseUint(strings.TrimSpace(string(text)), 10, 32)
	return uint32(pid)
}

// lockAgent returns the Agent that already works with this state folder, or 0
// and the lock. Where the file cannot be locked the Agent works as before.
func lockAgent(stateDir string, patience time.Duration) (unlock func(), other uint32) {
	unlock = func() {}
	if os.MkdirAll(stateDir, 0o700) != nil {
		return unlock, 0
	}
	file, err := os.OpenFile(filepath.Join(stateDir, agentLockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return unlock, 0
	}
	for until := time.Now().Add(patience); ; time.Sleep(100 * time.Millisecond) {
		held, err := tryAgentLock(file)
		if held && time.Now().Before(until) {
			continue
		}
		if held {
			other = max(readAgentLock(file), 1) // never 0: somebody holds it
		}
		if held || err != nil {
			file.Close()
			return unlock, other
		}
		if file.Truncate(0) == nil {
			_, _ = file.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0)
		}
		return func() { file.Close() }, 0
	}
}

// agentHolding returns the living Agent of a state folder, 0 without one.
func agentHolding(cfg Config) uint32 {
	file, err := os.Open(filepath.Join(cfg.StateDir, agentLockName))
	if err != nil {
		return 0
	}
	defer file.Close() // gives a lock back that this function got
	if held, err := tryAgentLock(file); err != nil || !held {
		return 0
	}
	pid := readAgentLock(file)
	image, err := processImage(pid)
	if err != nil || !strings.EqualFold(filepath.Base(image), filepath.Base(cfg.BinaryPath)) {
		return 0
	}
	return pid
}

// noteHolder corrects the note of the command that started a second Agent, so
// that status and stop go on meaning the one that works.
func noteHolder(cfg Config) bool {
	pid := agentHolding(cfg)
	return pid != 0 && processMatches(pid, cfg.BinaryPath) && writeRunningPID(pid) == nil
}
