package service

import (
	"os/exec"
	"syscall"
)

// launchd ends the process group of a job that stops. A session of its own is
// another group.
func detach(_, program string, args []string) error {
	command := exec.Command(program, args...)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return err
	}
	go func() { _ = command.Wait() }()
	return nil
}
