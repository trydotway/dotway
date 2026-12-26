//go:build windows

package service

import (
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const windowsRunKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`

// Variables only so that an acceptance build can register beside the Agent a
// person uses on the same account. Releases never change them.
var (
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

func available() error { return preflightInstall() }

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
	if noteHolder(cfg) {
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
		HideWindow: true,
		// Without its own console the Agent would share the terminal that ran
		// "dotway up": closing that window would end the Agent.
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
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
	stopGuard(cfg)
	pid, err := readRunningPID()
	if err == nil {
		err = stopRegistered(cfg, pid)
	} else if errors.Is(err, registry.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return err
	}
	// The one that holds the state folder, if the note named another.
	if holder := agentHolding(cfg); holder != 0 {
		if image, imageErr := processImage(holder); imageErr == nil {
			return stopRegistered(Config{BinaryPath: image}, holder)
		}
	}
	return nil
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
		if !result.Running && !guarded(cfg) { // the guard still needs the note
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

// hideConsoleWindow hides only a console this process owns alone. A console
// shared with a shell is the user's terminal.
func hideConsoleWindow() {
	kernel32 := windows.NewLazySystemDLL("kernel32.dll")
	var attached [2]uint32
	count, _, _ := kernel32.NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&attached[0])), uintptr(len(attached)))
	if count != 1 {
		return
	}
	user32 := windows.NewLazySystemDLL("user32.dll")
	getConsoleWindow := kernel32.NewProc("GetConsoleWindow")
	showWindow := user32.NewProc("ShowWindow")
	if hwnd, _, _ := getConsoleWindow.Call(); hwnd != 0 {
		showWindow.Call(hwnd, 0)
	}
}

func runManaged(stateDir string, run func(context.Context) error) error {
	hideConsoleWindow()
	unlock, other := lockAgent(stateDir, agentLockPatience)
	defer unlock()
	if other != 0 {
		log.Printf("state=stopped reason=another_agent_runs pid=%d", other)
		if cfg, err := installedConfig(); err == nil {
			noteHolder(cfg)
		}
		return nil
	}
	pid := uint32(os.Getpid())
	_ = writeRunningPID(pid)
	writeNote("FailedPID", 0)
	startGuard(pid)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	err := run(ctx)
	if err != nil && ctx.Err() == nil {
		writeNote("FailedPID", pid) // the guard starts it again
		return err
	}
	clearRunningPID(pid)
	return err
}
