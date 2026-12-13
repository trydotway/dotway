//go:build windows

package tools

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
)

func terminateProcessTree(pid int) error {
	if pid <= 0 {
		return errors.New("invalid pid")
	}
	cmd := exec.Command("taskkill.exe", "/PID", strconv.Itoa(pid), "/T", "/F")
	if out, err := cmd.CombinedOutput(); err != nil {
		if p, findErr := os.FindProcess(pid); findErr == nil {
			if killErr := p.Kill(); killErr == nil {
				return nil
			}
		}
		return errors.New(string(out))
	}
	return nil
}

func terminateSingleProcess(pid int) error {
	if pid <= 0 {
		return errors.New("invalid pid")
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}
