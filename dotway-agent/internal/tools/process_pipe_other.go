//go:build !windows

package tools

import "os/exec"

func configurePipeProcess(*exec.Cmd) {}
