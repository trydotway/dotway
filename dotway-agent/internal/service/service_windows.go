//go:build windows

package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	windowsRunKeyPath    = `Software\Microsoft\Windows\CurrentVersion\Run`
	windowsConfigKeyPath = `Software\Dotway\Agent`
	windowsRunValueName  = "Dotway Agent"
)

func preflightInstall() error {
	key, err := registry.OpenKey(registry.CURRENT_USER, windowsRunKeyPath, registry.SET_VALUE)
	if err == nil {
		return key.Close()
	}
	if !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	key, _, err = registry.CreateKey(registry.CURRENT_USER, windowsRunKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	return key.Close()
}

func install(c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(c.StateDir, 0o700); err != nil {
		return err
	}
	cfgKey, _, err := registry.CreateKey(registry.CURRENT_USER, windowsConfigKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer cfgKey.Close()
	for name, value := range map[string]string{
		"BinaryPath": c.BinaryPath,
		"StateDir":   c.StateDir,
		"ServerURL":  c.ServerURL,
	} {
		if err = cfgKey.SetStringValue(name, value); err != nil {
			return err
		}
	}
	runKey, _, err := registry.CreateKey(registry.CURRENT_USER, windowsRunKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer runKey.Close()
	return runKey.SetStringValue(windowsRunValueName, composeServiceBinaryPath(c, syscall.EscapeArg))
}

func installedConfig() (Config, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, windowsConfigKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return Config{}, err
	}
	defer key.Close()
	binaryPath, _, err := key.GetStringValue("BinaryPath")
	if err != nil {
		return Config{}, err
	}
	stateDir, _, err := key.GetStringValue("StateDir")
	if err != nil {
		return Config{}, err
	}
	serverURL, _, err := key.GetStringValue("ServerURL")
	if err != nil {
		return Config{}, err
	}
	cfg := Config{BinaryPath: binaryPath, StateDir: stateDir, ServerURL: serverURL}
	if err = cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func readRunningPID() (uint32, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, windowsConfigKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return 0, err
	}
	defer key.Close()
	value, _, err := key.GetIntegerValue("RunningPID")
	if err != nil {
		return 0, err
	}
	if value == 0 || value > 1<<32-1 {
		return 0, errors.New("invalid Dotway Agent process identifier")
	}
	return uint32(value), nil
}

func writeRunningPID(pid uint32) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, windowsConfigKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	return key.SetDWordValue("RunningPID", pid)
}

func clearRunningPID(expected uint32) {
	key, err := registry.OpenKey(registry.CURRENT_USER, windowsConfigKeyPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer key.Close()
	value, _, err := key.GetIntegerValue("RunningPID")
	if err == nil && uint32(value) == expected {
		_ = key.DeleteValue("RunningPID")
	}
}

func processImage(pid uint32) (string, error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(handle)
	buffer := make([]uint16, 32768)
	size := uint32(len(buffer))
	if err = windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buffer[:size]), nil
}

func processMatches(pid uint32, binaryPath string) bool {
	image, err := processImage(pid)
	if err != nil {
		return false
	}
	want, err := filepath.Abs(binaryPath)
	if err != nil {
		return false
	}
	got, err := filepath.Abs(image)
	if err != nil {
		return false
	}
	return strings.EqualFold(filepath.Clean(got), filepath.Clean(want))
}

func start() error {
	cfg, err := installedConfig()
	if errors.Is(err, registry.ErrNotExist) {
		return os.ErrNotExist
	}
	if err != nil {
		return err
	}
	if pid, pidErr := readRunningPID(); pidErr == nil && processMatches(pid, cfg.BinaryPath) {
		return nil
	}
	return startRegistered(cfg)
}

func startRegistered(cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	stdout, err := os.OpenFile(filepath.Join(cfg.StateDir, "agent.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer stdout.Close()
	stderr, err := os.OpenFile(filepath.Join(cfg.StateDir, "agent.err.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer stderr.Close()
	command := exec.Command(cfg.BinaryPath, cfg.ServiceArgs()...)
	command.Stdout = stdout
	command.Stderr = stderr
	command.Stdin = nil
	command.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}
	if err = command.Start(); err != nil {
		return err
	}
	pid := uint32(command.Process.Pid)
	if err = writeRunningPID(pid); err != nil {
		_ = command.Process.Kill()
		return err
	}
	return command.Process.Release()
}

func stop() error {
	cfg, err := installedConfig()
	if errors.Is(err, registry.ErrNotExist) {
		return os.ErrNotExist
	}
	if err != nil {
		return err
	}
	pid, err := readRunningPID()
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return stopRegistered(cfg, pid)
}

func stopRegistered(cfg Config, pid uint32) error {
	if !processMatches(pid, cfg.BinaryPath) {
		clearRunningPID(pid)
		return nil
	}
	process, err := os.FindProcess(int(pid))
	if err != nil {
		return err
	}
	if err = process.Kill(); err != nil {
		if !processMatches(pid, cfg.BinaryPath) {
			clearRunningPID(pid)
			return nil
		}
		return err
	}
	deadline := time.Now().Add(20 * time.Second)
	for processMatches(pid, cfg.BinaryPath) {
		if time.Now().After(deadline) {
			return errors.New("Dotway Agent did not stop within 20s")
		}
		time.Sleep(100 * time.Millisecond)
	}
	clearRunningPID(pid)
	return nil
}

func uninstall() error {
	_ = stop()
	runKey, err := registry.OpenKey(registry.CURRENT_USER, windowsRunKeyPath, registry.SET_VALUE)
	if err == nil {
		_ = runKey.DeleteValue(windowsRunValueName)
		runKey.Close()
	} else if !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	err = registry.DeleteKey(registry.CURRENT_USER, windowsConfigKeyPath)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}

func status() (Status, error) {
	result := Status{Manager: "windows-user-startup"}
	cfg, err := installedConfig()
	if errors.Is(err, registry.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	runKey, err := registry.OpenKey(registry.CURRENT_USER, windowsRunKeyPath, registry.QUERY_VALUE)
	if err == nil {
		value, _, valueErr := runKey.GetStringValue(windowsRunValueName)
		runKey.Close()
		result.Installed = valueErr == nil && strings.TrimSpace(value) != ""
		result.Enabled = result.Installed
	} else if !errors.Is(err, registry.ErrNotExist) {
		return result, err
	}
	if pid, pidErr := readRunningPID(); pidErr == nil {
		result.Running = processMatches(pid, cfg.BinaryPath)
		if !result.Running {
			clearRunningPID(pid)
		}
	}
	if result.Running {
		if pid, pidErr := readRunningPID(); pidErr == nil {
			result.Detail = "pid=" + strconv.FormatUint(uint64(pid), 10) + " user-session"
		}
	}
	return result, nil
}

func hideConsoleWindow() {
	kernel32 := windows.NewLazySystemDLL("kernel32.dll")
	user32 := windows.NewLazySystemDLL("user32.dll")
	getConsoleWindow := kernel32.NewProc("GetConsoleWindow")
	showWindow := user32.NewProc("ShowWindow")
	if hwnd, _, _ := getConsoleWindow.Call(); hwnd != 0 {
		showWindow.Call(hwnd, 0)
	}
}

func runManaged(run func(context.Context) error) error {
	hideConsoleWindow()
	pid := uint32(os.Getpid())
	_ = writeRunningPID(pid)
	defer clearRunningPID(pid)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	return run(ctx)
}
