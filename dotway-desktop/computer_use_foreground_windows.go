//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/windows"

	"dotway.dev/desktop/internal/agentctl"
)

var (
	foregroundUser32             = windows.NewLazySystemDLL("user32.dll")
	allowSetForegroundWindowProc = foregroundUser32.NewProc("AllowSetForegroundWindow")
)

func allowComputerUseAgentForeground(parent context.Context, controller *agentctl.Controller) error {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		status, err := controller.Status(ctx)
		if err == nil {
			if status.Service.Manager != "" && status.Service.Manager != "windows-user-startup" {
				return fmt.Errorf("managed Agent is not in the interactive Windows user session")
			}
			if pid, ok := status.AgentPID(); ok {
				result, _, callErr := allowSetForegroundWindowProc.Call(uintptr(pid))
				if result == 0 {
					if callErr == nil || errors.Is(callErr, windows.ERROR_SUCCESS) {
						return errors.New("AllowSetForegroundWindow refused the managed Agent")
					}
					return fmt.Errorf("AllowSetForegroundWindow refused the managed Agent: %w", callErr)
				}
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return errors.New("managed Agent PID was not available for foreground handoff")
		case <-ticker.C:
		}
	}
}
