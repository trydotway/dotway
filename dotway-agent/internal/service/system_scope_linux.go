//go:build linux

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const linuxSystemUnitPath = "/etc/systemd/system/" + Name + ".service"

type linuxSystemIdentity struct {
	User, Group, Home string
	UID, GID          int
}

func requireSystemServiceAdmin() error {
	if os.Geteuid() != 0 {
		return errors.New("Dotway system service management requires root; rerun the same reviewed command with administrative privilege")
	}
	return nil
}

func resolveLinuxSystemIdentity(name string) (linuxSystemIdentity, error) {
	entry, err := user.Lookup(name)
	if err != nil {
		return linuxSystemIdentity{}, fmt.Errorf("resolve Dotway service user %q: %w", name, err)
	}
	uid, err := strconv.Atoi(entry.Uid)
	if err != nil || uid <= 0 {
		return linuxSystemIdentity{}, errors.New("Dotway system service must run as an existing non-root account")
	}
	gid, err := strconv.Atoi(entry.Gid)
	if err != nil || gid < 0 {
		return linuxSystemIdentity{}, errors.New("Dotway system service account has an invalid primary group")
	}
	group, err := user.LookupGroupId(entry.Gid)
	if err != nil {
		return linuxSystemIdentity{}, fmt.Errorf("resolve Dotway service primary group: %w", err)
	}
	if !filepath.IsAbs(entry.HomeDir) || strings.ContainsAny(entry.Username+group.Name+entry.HomeDir, "\x00\r\n") {
		return linuxSystemIdentity{}, errors.New("Dotway system service account metadata is invalid")
	}
	return linuxSystemIdentity{User: entry.Username, Group: group.Name, Home: entry.HomeDir, UID: uid, GID: gid}, nil
}

func validateLinuxSystemBinaryPath(path string) error {
	binary, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect Dotway system service binary: %w", err)
	}
	binaryStat, ok := binary.Sys().(*syscall.Stat_t)
	if !binary.Mode().IsRegular() || binary.Mode()&os.ModeSymlink != 0 || binary.Mode().Perm()&0o111 == 0 ||
		!ok || binaryStat.Uid != 0 || binary.Mode().Perm()&0o022 != 0 {
		return errors.New("Dotway system service binary must be a root-owned executable regular file that is not group/other writable")
	}
	return nil
}

func validateLinuxSystemStatePath(path string, identity linuxSystemIdentity) error {
	state, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect Dotway system service state directory: %w", err)
	}
	if !state.IsDir() || state.Mode()&os.ModeSymlink != 0 {
		return errors.New("Dotway system service state path must be a real directory")
	}
	stat, ok := state.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != identity.UID || int(stat.Gid) != identity.GID {
		return fmt.Errorf("Dotway state directory must be owned by %s:%s", identity.User, identity.Group)
	}
	if state.Mode().Perm()&0o077 != 0 {
		return errors.New("Dotway system service state directory must not grant group or other permissions")
	}
	return nil
}

func validateLinuxSystemPaths(c SystemConfig, identity linuxSystemIdentity) error {
	if err := validateLinuxSystemBinaryPath(c.BinaryPath); err != nil {
		return err
	}
	return validateLinuxSystemStatePath(c.StateDir, identity)
}

func renderSystemSystemd(c SystemConfig, identity linuxSystemIdentity) []byte {
	args := []string{systemdQuote(c.BinaryPath)}
	for _, arg := range c.ServiceArgs() {
		args = append(args, systemdQuote(arg))
	}
	lines := []string{
		"[Unit]",
		"Description=Dotway Agent (system Headless Core)",
		"Documentation=https://dotway.dev",
		"After=network-online.target",
		"Wants=network-online.target",
		"StartLimitIntervalSec=60",
		"StartLimitBurst=5",
		"",
		"[Service]",
		"Type=simple",
		"User=" + identity.User,
		"Group=" + identity.Group,
		"Environment=" + systemdQuote("HOME="+identity.Home),
		"Environment=" + systemdQuote("XDG_CONFIG_HOME="+filepath.Join(identity.Home, ".config")),
		"WorkingDirectory=" + systemdQuote(c.StateDir),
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
		"WantedBy=multi-user.target",
		"",
	}
	return []byte(strings.Join(lines, string([]byte{10})))
}

func systemSystemctl(args ...string) error {
	command := exec.Command("systemctl", args...)
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	return command.Run()
}

func preflightSystemInstall() error {
	if err := requireSystemServiceAdmin(); err != nil {
		return err
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return errors.New("systemctl is required for the Dotway Linux system service")
	}
	info, err := os.Lstat(filepath.Dir(linuxSystemUnitPath))
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("the systemd system unit directory is unavailable or not a real directory")
	}
	return nil
}

func validateLinuxSystemRegistrationFile(info os.FileInfo, raw []byte) (SystemConfig, string, linuxSystemIdentity, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || !ok || stat.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
		return SystemConfig{}, "", linuxSystemIdentity{}, errors.New("Dotway system service registration must be a root-owned, non-writable regular file")
	}
	cfg, group, err := parseSystemServiceRegistration(string(raw))
	if err != nil {
		return SystemConfig{}, "", linuxSystemIdentity{}, err
	}
	identity, err := resolveLinuxSystemIdentity(cfg.RunAsUser)
	if err != nil {
		return SystemConfig{}, "", linuxSystemIdentity{}, err
	}
	if group != identity.Group || string(raw) != string(renderSystemSystemd(cfg, identity)) {
		return SystemConfig{}, "", linuxSystemIdentity{}, errors.New("Dotway system service registration differs from the generated contract")
	}
	return cfg, group, identity, nil
}

func installSystem(c SystemConfig) error {
	if err := preflightSystemInstall(); err != nil {
		return err
	}
	identity, err := resolveLinuxSystemIdentity(c.RunAsUser)
	if err != nil {
		return err
	}
	if err = validateLinuxSystemPaths(c, identity); err != nil {
		return err
	}

	var previous []byte
	previousMode := os.FileMode(0o644)
	existed := false
	if info, statErr := os.Lstat(linuxSystemUnitPath); statErr == nil {
		previous, err = readRegistrationFile(linuxSystemUnitPath)
		if err != nil {
			return err
		}
		if _, _, _, err = validateLinuxSystemRegistrationFile(info, previous); err != nil {
			return fmt.Errorf("existing system service is not a recognized Dotway registration: %w", err)
		}
		previousMode = info.Mode().Perm()
		existed = true
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}

	rollback := func() {
		if existed {
			_ = atomicWrite(linuxSystemUnitPath, previous, previousMode)
		} else {
			_ = os.Remove(linuxSystemUnitPath)
		}
		_ = systemSystemctl("daemon-reload")
	}
	if err = atomicWrite(linuxSystemUnitPath, renderSystemSystemd(c, identity), 0o644); err != nil {
		return err
	}
	if err = systemSystemctl("daemon-reload"); err != nil {
		rollback()
		return err
	}
	if err = systemSystemctl("enable", Name+".service"); err != nil {
		rollback()
		return err
	}
	return nil
}

func verifyInstalledSystemRegistration() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	registration, err := currentSystemRegistration(ctx)
	if err != nil {
		return err
	}
	if !registration.Installed {
		return os.ErrNotExist
	}
	return nil
}

func startSystem() error {
	if err := requireSystemServiceAdmin(); err != nil {
		return err
	}
	if err := verifyInstalledSystemRegistration(); err != nil {
		return err
	}
	_ = systemSystemctl("reset-failed", Name+".service")
	return systemSystemctl("enable", "--now", Name+".service")
}

func stopSystem() error {
	if err := requireSystemServiceAdmin(); err != nil {
		return err
	}
	if err := verifyInstalledSystemRegistration(); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return systemSystemctl("disable", "--now", Name+".service")
}

func uninstallSystem() error {
	if err := requireSystemServiceAdmin(); err != nil {
		return err
	}
	if err := verifyInstalledSystemRegistration(); errors.Is(err, os.ErrNotExist) {
		return systemSystemctl("daemon-reload")
	} else if err != nil {
		return err
	}
	if err := systemSystemctl("disable", "--now", Name+".service"); err != nil {
		return err
	}
	if err := os.Remove(linuxSystemUnitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return systemSystemctl("daemon-reload")
}

func statusSystem() (Status, error) {
	info, err := os.Lstat(linuxSystemUnitPath)
	if errors.Is(err, os.ErrNotExist) {
		return Status{Manager: "systemd-system"}, nil
	}
	if err != nil {
		return Status{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return Status{Installed: true, Manager: "systemd-system"}, errors.New("Dotway system service registration is not a regular file")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err = currentSystemRegistration(ctx); err != nil {
		return Status{Installed: true, Manager: "systemd-system", Detail: err.Error()}, err
	}
	enabled := exec.Command("systemctl", "is-enabled", "--quiet", Name+".service").Run() == nil
	running := exec.Command("systemctl", "is-active", "--quiet", Name+".service").Run() == nil
	return Status{Installed: true, Enabled: enabled, Running: running, Manager: "systemd-system"}, nil
}

func parseSystemServiceRegistration(unit string) (SystemConfig, string, error) {
	cfg, err := parseSystemdRegistration(unit)
	if err != nil {
		return SystemConfig{}, "", err
	}
	section, users, groups := "", []string{}, []string{}
	for _, source := range strings.Split(unit, "\n") {
		line := strings.TrimSpace(source)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || section != "[Service]" {
			continue
		}
		switch strings.TrimSpace(key) {
		case "User":
			users = append(users, strings.Trim(strings.TrimSpace(value), `"`))
		case "Group":
			groups = append(groups, strings.Trim(strings.TrimSpace(value), `"`))
		}
	}
	if len(users) != 1 || len(groups) != 1 || users[0] == "" || groups[0] == "" || strings.ContainsAny(users[0]+groups[0], "\x00\r\n") {
		return SystemConfig{}, "", errors.New("system service registration must contain one non-empty User and Group")
	}
	system := SystemConfig{Config: cfg, RunAsUser: users[0]}
	if err = system.Validate(); err != nil {
		return SystemConfig{}, "", err
	}
	return system, groups[0], nil
}

func currentSystemRegistration(ctx context.Context) (SystemRegistration, error) {
	raw, err := readRegistrationFile(linuxSystemUnitPath)
	if errors.Is(err, os.ErrNotExist) {
		return SystemRegistration{Schema: 1, Scope: "system"}, nil
	}
	if err != nil {
		return SystemRegistration{}, err
	}
	info, err := os.Lstat(linuxSystemUnitPath)
	if err != nil {
		return SystemRegistration{}, err
	}
	cfg, group, _, err := validateLinuxSystemRegistrationFile(info, raw)
	if err != nil {
		return SystemRegistration{}, err
	}
	out, err := exec.CommandContext(ctx, "systemctl", "show", Name+".service", "--no-pager",
		"--property=FragmentPath,DropInPaths,NeedDaemonReload,User,Group").Output()
	if err != nil {
		if ctx.Err() != nil {
			return SystemRegistration{}, ctx.Err()
		}
		return SystemRegistration{}, errors.New("cannot verify the registered Dotway system service")
	}
	if err = validateSystemdRegistrationSource(linuxSystemUnitPath, string(out)); err != nil {
		return SystemRegistration{}, err
	}
	properties := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			properties[key] = value
		}
	}
	if properties["User"] != cfg.RunAsUser || properties["Group"] != group {
		return SystemRegistration{}, errors.New("loaded Dotway system service account differs from its registration")
	}
	return SystemRegistration{
		Schema: 1, Installed: true, Scope: "system", BinaryPath: cfg.BinaryPath,
		StateDir: cfg.StateDir, ServerURL: cfg.ServerURL, RunAsUser: cfg.RunAsUser,
	}, nil
}
