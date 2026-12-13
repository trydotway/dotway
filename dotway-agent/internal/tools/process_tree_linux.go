//go:build linux

package tools

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func terminateProcessTree(pid int) error {
	if pid <= 1 {
		return errors.New("invalid pid")
	}
	// PTY job control creates additional process groups. Kill every member of the
	// owned terminal session, not only the leader's process group.
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return err
	}
	type procInfo struct{ ppid, session int }
	processes := map[int]procInfo{}
	for _, entry := range entries {
		child, parseErr := strconv.Atoi(entry.Name())
		if parseErr != nil {
			continue
		}
		raw, readErr := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if readErr != nil {
			continue
		}
		text := string(raw)
		at := strings.LastIndex(text, ")")
		if at < 0 {
			continue
		}
		fields := strings.Fields(text[at+1:])
		if len(fields) < 4 {
			continue
		}
		ppid, _ := strconv.Atoi(fields[1])
		session, _ := strconv.Atoi(fields[3])
		processes[child] = procInfo{ppid, session}
	}
	owned := map[int]bool{pid: true}
	for changed := true; changed; {
		changed = false
		for child, info := range processes {
			if !owned[child] && (info.session == pid || owned[info.ppid]) {
				owned[child] = true
				changed = true
			}
		}
	}
	var descendants []int
	for child := range owned {
		if child != pid {
			descendants = append(descendants, child)
		}
	}
	// Let the waiting shell reap its children before terminating the leader.
	for _, child := range descendants {
		_ = syscall.Kill(child, syscall.SIGKILL)
	}
	if len(descendants) > 0 {
		time.Sleep(10 * time.Millisecond)
	}
	err = syscall.Kill(-pid, syscall.SIGKILL)
	leaderErr := syscall.Kill(pid, syscall.SIGKILL)
	if err == nil || leaderErr == nil || errors.Is(leaderErr, syscall.ESRCH) {
		return nil
	}
	return leaderErr
}
func terminateSingleProcess(pid int) error {
	if pid <= 1 {
		return errors.New("invalid pid")
	}
	return syscall.Kill(pid, syscall.SIGKILL)
}
