//go:build windows

package tools

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func configurePipeProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}
}
