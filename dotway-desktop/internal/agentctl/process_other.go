//go:build !windows

package agentctl

import "os/exec"

func configureDesktopProcess(_ *exec.Cmd) {}
