//go:build !linux

package service

import "context"

// Windows has a lock of its own, see agent_lock_windows.go. launchd runs one
// Agent for each user.

func outdated(Config) bool { return false }

func WorkingAgent(string) (AgentProcess, bool) { return AgentProcess{}, false }

func HoldAgent(context.Context, string) (release func(), other *AgentProcess) {
	return func() {}, nil
}

func EndAgent(context.Context, string) error { return nil }
