package codexapp

import (
	"os/exec"

	"golang.org/x/sys/windows"
)

func hideWindow(cmd *exec.Cmd) { cmd.SysProcAttr = &windows.SysProcAttr{HideWindow: true} }
