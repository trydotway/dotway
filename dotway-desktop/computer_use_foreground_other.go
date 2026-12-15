//go:build !windows

package main

import (
	"context"

	"dotway.dev/desktop/internal/agentctl"
)

func allowComputerUseAgentForeground(context.Context, *agentctl.Controller) error {
	return nil
}
