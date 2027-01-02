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
	"time"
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
	}
	// No PrivateTmp, ProtectSystem and the like here. The systemd of a user can
	// give them only inside of a user namespace. Ubuntu 23.10 and later put
	// every program in one under the AppArmor profile "unprivileged_userns":
	// the Agent could not open "/" any more, so every file tool failed, and no
	// browser it started could build its sandbox.
	//
	// No UMask either: what the AI writes for the person gets the modes that the
	// file tools ask for, as with an Agent in a terminal. Dotway's own files
	// name theirs.
	for _, entry := range serviceEnvironment() {
		lines = append(lines, "Environment="+systemdQuote(entry))
	}
	lines = append(lines,
		"",
		"[Install]",
		"WantedBy=default.target",
		"",
	)
	return []byte(strings.Join(lines, string([]byte{10})))
}

// outdated says that an earlier Dotway wrote the registration in another way.
func outdated(c Config) bool {
	path, err := userUnitPath()
	if err != nil {
		return false
	}
	raw, err := readRegistrationFile(path)
	return err == nil && string(raw) != string(renderSystemd(c))
}

// serviceSettings are settings of the person that the background Agent needs as
// well. Without them it would be another Agent than the one in a terminal.
var serviceSettings = append([]string{"DOTWAY_HOME"}, buildSettings...)

// serviceEnvironment takes the settings from this process, or else from the
// registration that is replaced: "dotway up" in another terminal must not
// change them.
func serviceEnvironment() []string {
	former := map[string]string{}
	if path, err := userUnitPath(); err == nil {
		if raw, err := readRegistrationFile(path); err == nil {
			former = unitEnvironment(string(raw))
		}
	}
	var out []string
	for _, name := range serviceSettings {
		value := strings.TrimSpace(os.Getenv(name))
		if value == "" {
			value = former[name]
		}
		if value == "" || strings.ContainsAny(value, "\n\r$") || name == "DOTWAY_HOME" && !filepath.IsAbs(value) {
			continue
		}
		out = append(out, name+"="+value)
	}
	return out
}

func unitEnvironment(unit string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(unit, "\n") {
		value, ok := strings.CutPrefix(strings.TrimSpace(line), "Environment=")
		if !ok {
			continue
		}
		args, err := parseGeneratedSystemdArgs(value)
		if err != nil || len(args) != 1 {
			continue
		}
		if name, value, ok := strings.Cut(args[0], "="); ok {
			out[name] = value
		}
	}
	return out
}

func systemctl(args ...string) error {
	command := userSystemctl(context.Background(), args...)
	command.Stdout, command.Stderr = Output, Errors
	return command.Run()
}

// userSystemctl also works in a session without XDG_RUNTIME_DIR, such as
// "su" or some SSH setups, as long as the user's manager is running.
func userSystemctl(ctx context.Context, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...)
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		dir := "/run/user/" + strconv.Itoa(os.Getuid())
		if info, err := os.Stat(filepath.Join(dir, "systemd")); err == nil && info.IsDir() {
			command.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+dir)
		}
	}
	return command
}

type notifyContextFunc func(context.Context, ...os.Signal) (context.Context, context.CancelFunc)

func runManagedWithNotify(stateDir string, run func(context.Context) error, notify notifyContextFunc) error {
	ctx, stop := notify(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// An Agent in a terminal goes first. This one waits and takes over when it
	// ends, and says nothing about the connection until then.
	release, other := holdAgent(ctx, stateDir, agentBackground, -1)
	defer release()
	if other != nil {
		return nil // told to stop while it waited
	}
	return withDesktop(ctx, run)
}

func runManaged(stateDir string, run func(context.Context) error) error {
	return runManagedWithNotify(stateDir, run, signal.NotifyContext)
}

func preflightInstall() error { return nil }

func available() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := userSystemctl(ctx, "show", "--property=Version").Run(); err != nil {
		return errors.New("this session has no systemd user service manager")
	}
	return nil
}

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
		out, checkErr := userSystemctl(context.Background(), "show", Name+".service", "--property=LoadState", "--value").Output()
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
	enabled := userSystemctl(context.Background(), "is-enabled", "--quiet", Name+".service").Run() == nil
	running := userSystemctl(context.Background(), "is-active", "--quiet", Name+".service").Run() == nil
	return Status{Installed: installed, Enabled: enabled, Running: running, Manager: "systemd-user"}, nil
}
