//go:build !windows

package agentctl

import (
	"os"
	"os/exec"
)

func configureDesktopProcess(_ *exec.Cmd) {}

// The core ends an interrupted command with the former connection working or
// cleanly off.
func interruptCore(process *os.Process) error { return process.Signal(os.Interrupt) }
