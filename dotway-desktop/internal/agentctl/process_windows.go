package agentctl

import (
	"os/exec"
	"syscall"
)

func configureDesktopProcess(cmd *exec.Cmd) {
	const createNoWindow = 0x08000000
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
}
