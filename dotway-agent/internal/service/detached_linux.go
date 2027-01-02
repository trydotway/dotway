package service

import (
	"context"
	"os"
	"os/exec"
	"syscall"

	"dotway.dev/agent/internal/userunit"
)

// Stopping the Agent ends everything in its control group (KillMode=mixed), so
// the program gets a unit of its own. Without one it must not start: it would
// end after the old Agent stopped and before the new one runs.
func detach(description, program string, args []string) error {
	if userunit.Inside() {
		return userunit.Start(context.Background(), userunit.Program{Path: program, Args: args, Env: os.Environ(), Description: description})
	}
	command := exec.Command(program, args...)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return err
	}
	go func() { _ = command.Wait() }() // no zombie while this Agent still runs
	return nil
}
