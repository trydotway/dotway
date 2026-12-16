package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

func prepareMachineLaunch() error {
	files, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFilesX64, 0)
	if err != nil {
		return nil
	}
	exe, err := os.Executable()
	if err != nil || !strings.EqualFold(exe, filepath.Join(files, "Dotway", "dotway.exe")) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, defaultAgentPath(), "service", "adopt-msi")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if err := cmd.Run(); err != nil {
		title, _ := windows.UTF16PtrFromString("Dotway Setup")
		detail, _ := windows.UTF16PtrFromString("Could not switch the existing Dotway profile to this installation. Exit the previous Dotway app and start Dotway from the Start menu as the same Windows user. Do not enroll again.")
		windows.MessageBox(0, detail, title, windows.MB_OK|windows.MB_ICONWARNING)
		return fmt.Errorf("adopt installed profile: %w", err)
	}
	return nil
}
