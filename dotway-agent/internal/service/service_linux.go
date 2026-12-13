//go:build linux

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
)

func userUnitPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user", Name+".service"), nil
}

func systemdQuote(value string) string {
	return strings.ReplaceAll(strconv.Quote(value), "%", "%%")
}

func renderSystemd(c Config) []byte {
	args := []string{systemdQuote(c.BinaryPath)}
	for _, arg := range c.ServiceArgs() {
		args = append(args, systemdQuote(arg))
	}
	lines := []string{
		"[Unit]",
		"Description=Dotway Agent",
		"Documentation=https://dotway.dev",
		"After=network-online.target",
		"Wants=network-online.target",
		"StartLimitIntervalSec=60",
		"StartLimitBurst=5",
		"",
		"[Service]",
		"Type=simple",
		"ExecStart=" + strings.Join(args, " "),
		"Restart=on-failure",
		"RestartPreventExitStatus=78",
		"RestartSec=5s",
		"TimeoutStopSec=20s",
		"KillMode=mixed",
		"NoNewPrivileges=true",
		"PrivateTmp=true",
		"UMask=0077",
		"",
		"[Install]",
		"WantedBy=default.target",
		"",
	}
	return []byte(strings.Join(lines, string([]byte{10})))
}

func systemctl(args ...string) error {
	command := exec.Command("systemctl", append([]string{"--user"}, args...)...)
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	return command.Run()
}

type notifyContextFunc func(context.Context, ...os.Signal) (context.Context, context.CancelFunc)

func runManagedWithNotify(run func(context.Context) error, notify notifyContextFunc) error {
	ctx, stop := notify(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx)
}

func runManaged(run func(context.Context) error) error {
	return runManagedWithNotify(run, signal.NotifyContext)
}

func preflightInstall() error { return nil }

func install(c Config) error {
	path, err := userUnitPath()
	if err != nil {
		return err
	}
	if err = atomicWrite(path, renderSystemd(c), 0o600); err != nil {
		return err
	}
	if err = systemctl("daemon-reload"); err != nil {
		return err
	}
	return systemctl("enable", Name+".service")
}

func start() error {
	// An explicit user retry may follow a previous crash-rate limit.
	_ = systemctl("reset-failed", Name+".service")
	return systemctl("start", Name+".service")
}

func stop() error {
	err := systemctl("stop", Name+".service")
	if status, ok := err.(*exec.ExitError); ok && (status.ExitCode() == 4 || status.ExitCode() == 5) {
		// Confirm that a missing-unit exit is an idempotent Stop.
		out, checkErr := exec.Command("systemctl", "--user", "show", Name+".service", "--property=LoadState", "--value").Output()
		if checkErr == nil && strings.TrimSpace(string(out)) == "not-found" {
			return os.ErrNotExist
		}
	}
	return err
}

func uninstall() error {
	path, err := userUnitPath()
	if err != nil {
		return err
	}
	_ = systemctl("disable", "--now", Name+".service")
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return systemctl("daemon-reload")
}

func status() (Status, error) {
	path, err := userUnitPath()
	if err != nil {
		return Status{}, err
	}
	_, statErr := os.Stat(path)
	installed := statErr == nil
	enabled := exec.Command("systemctl", "--user", "is-enabled", "--quiet", Name+".service").Run() == nil
	running := exec.Command("systemctl", "--user", "is-active", "--quiet", Name+".service").Run() == nil
	return Status{Installed: installed, Enabled: enabled, Running: running, Manager: "systemd-user"}, nil
}
