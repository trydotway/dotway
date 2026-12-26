package agentctl

import (
	"os"
	"os/exec"
	"syscall"
)

// Windows has no interrupt for a process without a console.
func interruptCore(process *os.Process) error { return process.Kill() }

func configureDesktopProcess(cmd *exec.Cmd) {
	const createNoWindow = 0x08000000
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
}
