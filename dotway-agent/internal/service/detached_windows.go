package service

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func detach(_, program string, args []string) error {
	command := exec.Command(program, args...)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS}
	if err := command.Start(); err != nil {
		return err
	}
	return command.Process.Release()
}
