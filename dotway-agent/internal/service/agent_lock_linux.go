//go:build linux

package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Two Agents with one identity push each other off the Gateway for ever. A
// background Agent and one in a terminal can meet on Linux: the App or "dotway
// up" starts the first while the second still runs. So whoever works holds a
// lock on the state folder for as long as it lives, whatever way it ends, and
// writes its number and its kind into the file.

const (
	agentLockName   = "agent.lock"
	agentBackground = "background"
	agentTerminal   = "terminal"

	agentHoldPatience = 3 * time.Second // covers an Agent that is just ending
	agentEndPatience  = 20 * time.Second
)

var agentLockPoll = 500 * time.Millisecond

func openAgentLock(stateDir string, flags int) (*os.File, error) {
	return os.OpenFile(filepath.Join(stateDir, agentLockName), flags|unix.O_NOFOLLOW, 0o600)
}

// The lock belongs to the open file, not to the process, so no other part of
// this program can lose it by closing the file.
func agentLockRange() *unix.Flock_t {
	return &unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}
}

func tryAgentLock(file *os.File) (held bool, err error) {
	err = unix.FcntlFlock(file.Fd(), unix.F_OFD_SETLK, agentLockRange())
	if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EACCES) {
		return true, nil
	}
	return false, err
}

// WorkingAgent is the Agent that works with a state folder now. It only looks:
// an Agent that starts at the same moment is not disturbed.
func WorkingAgent(stateDir string) (AgentProcess, bool) {
	file, err := openAgentLock(stateDir, os.O_RDWR)
	if err != nil {
		return AgentProcess{}, false
	}
	defer file.Close()
	lock := agentLockRange()
	if unix.FcntlFlock(file.Fd(), unix.F_OFD_GETLK, lock) != nil || lock.Type == unix.F_UNLCK {
		return AgentProcess{}, false
	}
	return readAgentLock(file), true
}

func readAgentLock(file *os.File) AgentProcess {
	text, _ := io.ReadAll(io.NewSectionReader(file, 0, 64))
	fields := strings.Fields(string(text))
	if len(fields) != 2 {
		return AgentProcess{}
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return AgentProcess{}
	}
	return AgentProcess{PID: pid, Background: fields[1] == agentBackground}
}

// holdAgent returns the lock, or the Agent that has it. Where the file cannot
// be locked the Agent works as before.
func holdAgent(ctx context.Context, stateDir, kind string, patience time.Duration) (release func(), other *AgentProcess) {
	release = func() {}
	if stateDir == "" || os.MkdirAll(stateDir, 0o700) != nil {
		return release, nil
	}
	file, err := openAgentLock(stateDir, os.O_RDWR|os.O_CREATE)
	if err != nil {
		return release, nil
	}
	said := false
	for until := time.Now().Add(patience); ; {
		held, err := tryAgentLock(file)
		if err != nil {
			file.Close()
			return release, nil
		}
		if !held {
			break
		}
		process := readAgentLock(file)
		if patience >= 0 && time.Now().After(until) || ctx.Err() != nil {
			file.Close()
			return release, &process
		}
		if patience < 0 && !said {
			said = true
			log.Printf("state=waiting reason=another_agent_runs pid=%d", process.PID)
		}
		select {
		case <-ctx.Done():
		case <-time.After(min(agentLockPoll, max(time.Until(until), 50*time.Millisecond))):
		}
	}
	if file.Truncate(0) == nil {
		_, _ = file.WriteAt(fmt.Appendf(nil, "%d %s\n", os.Getpid(), kind), 0)
	}
	return func() { file.Close() }, nil
}

// HoldAgent is for an Agent in a terminal: it leaves if another one works.
func HoldAgent(ctx context.Context, stateDir string) (release func(), other *AgentProcess) {
	return holdAgent(ctx, stateDir, agentTerminal, agentHoldPatience)
}

// EndAgent asks an Agent in a terminal to end, and waits for it. The background
// one is left to its manager, which would start it again.
func EndAgent(ctx context.Context, stateDir string) error {
	process, working := WorkingAgent(stateDir)
	if !working || process.Background {
		return nil
	}
	if process.PID == 0 || process.PID == os.Getpid() || !agentProgram(process.PID) {
		return errors.New("another Dotway Agent works with this profile and could not be recognised")
	}
	if err := syscall.Kill(process.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("the Dotway Agent in a terminal (process %d) could not be stopped: %w", process.PID, err)
	}
	for until := time.Now().Add(agentEndPatience); time.Now().Before(until) && ctx.Err() == nil; time.Sleep(50 * time.Millisecond) {
		if now, working := WorkingAgent(stateDir); !working || now.PID != process.PID {
			return nil
		}
	}
	return fmt.Errorf("the Dotway Agent in a terminal (process %d) did not end", process.PID)
}

// agentProgram keeps a number that was given to another program since from
// being signalled.
func agentProgram(pid int) bool {
	folder := filepath.Join("/proc", strconv.Itoa(pid))
	info, err := os.Stat(folder)
	if err != nil {
		return false
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !ok || int(owner.Uid) != os.Getuid() {
		return false
	}
	image, err := os.Readlink(filepath.Join(folder, "exe"))
	if err != nil {
		return false
	}
	name := filepath.Base(strings.TrimSuffix(image, " (deleted)"))
	return name == "dotway" || name == "dotway-agent" || name == filepath.Base(os.Args[0])
}
