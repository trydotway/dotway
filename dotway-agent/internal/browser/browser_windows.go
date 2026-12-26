package browser

import (
	"errors"
	"os/exec"
	"runtime"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func windowsSubsystem() bool { return false }

// open asks Windows for the default browser and, when that is broken, starts
// an installed one. Edge is part of Windows.
func open(link, _ string) error {
	if shellOpen(link) == nil {
		return nil
	}
	for _, name := range []string{"msedge.exe", "chrome.exe", "firefox.exe", "brave.exe"} {
		if path := appPath(name); path != "" && start(path, link) == nil {
			return nil
		}
	}
	return ErrNoBrowser
}

func shellOpen(link string) error {
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	target, err := windows.UTF16PtrFromString(link)
	if err != nil {
		return err
	}
	// ShellExecute can hand the page to a COM object, which needs this.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err = windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE); err == nil || errors.Is(err, windows.Errno(1)) {
		defer windows.CoUninitialize()
	}
	return windows.ShellExecute(0, verb, target, nil, nil, windows.SW_SHOWNORMAL)
}

func appPath(name string) string {
	for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		key, err := registry.OpenKey(root, `Software\Microsoft\Windows\CurrentVersion\App Paths\`+name, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		path, _, err := key.GetStringValue("")
		_ = key.Close()
		if err == nil && path != "" {
			return path
		}
	}
	return ""
}

func start(path string, args ...string) error {
	command := exec.Command(path, args...)
	if err := command.Start(); err != nil {
		return err
	}
	return command.Process.Release()
}
