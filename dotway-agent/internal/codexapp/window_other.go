//go:build !windows

package codexapp

import "os/exec"

func hideWindow(*exec.Cmd) {}
