package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Only a normal user's first launch from the machine installation may rebind
// the former production package. State, identity and connection intent stay put.
const prodOrigin = "https://mcp.trydotway.com"

type msiPaths struct{ machine, programs, roaming string }

func (p msiPaths) legacy(path, file string) bool {
	for _, dir := range []string{"Dotway", "dotway-prod"} {
		if strings.EqualFold(path, filepath.Join(p.programs, dir, file)) {
			return true
		}
	}
	return false
}

type msiValues struct{ binary, state, server, agent, desktop, tray string }

func (p msiPaths) plan(old msiValues) (msiValues, error) {
	next := old
	target := filepath.Join(p.machine, "dotway-agent.exe")
	legacy := p.legacy(old.binary, "dotway-agent.exe")
	same := strings.EqualFold(old.binary, target)
	if old.binary != "" && !legacy && !same {
		return old, nil
	}
	if old.binary != "" && (!strings.EqualFold(filepath.Dir(old.state), p.roaming) ||
		old.server != prodOrigin || strings.ContainsAny(old.state, "\r\n\x00") || filepath.Clean(old.state) != old.state) {
		if legacy {
			return old, errors.New("unexpected legacy Dotway profile")
		}
		return old, nil
	}
	// No Run value means startup was disabled. Never synthesize one from BinaryPath.
	if old.agent != "" && old.binary != "" {
		args, err := windows.DecomposeCommandLine(old.agent)
		cfg, parseErr := configFromServiceArgs(args)
		if err != nil || parseErr != nil || !strings.EqualFold(cfg.StateDir, old.state) || cfg.ServerURL != old.server ||
			(!p.legacy(cfg.BinaryPath, "dotway-agent.exe") && !strings.EqualFold(cfg.BinaryPath, target)) {
			if !legacy && same {
				return old, nil
			}
			return old, errors.New("Agent startup does not match its registered profile")
		}
		if p.legacy(cfg.BinaryPath, "dotway-agent.exe") {
			cfg.BinaryPath = target
			next.agent = composeServiceBinaryPath(cfg, syscall.EscapeArg)
		}
	} else if old.agent != "" {
		return old, errors.New("Agent startup has no profile")
	}
	if legacy {
		next.binary = target
	}
	if old.desktop != "" {
		args, err := windows.DecomposeCommandLine(old.desktop)
		if err != nil || len(args) == 0 {
			return old, errors.New("invalid Desktop startup")
		}
		if p.legacy(args[0], "dotway.exe") {
			seen := map[string]bool{}
			for i := 1; i < len(args); i++ {
				key := args[i]
				if seen[key] {
					return old, errors.New("duplicate startup option")
				}
				seen[key] = true
				if key == "--autostart" {
					continue
				}
				i++
				if i >= len(args) {
					return old, errors.New("incomplete Desktop startup")
				}
				value := args[i]
				switch {
				case key == "--state-dir" && strings.EqualFold(value, old.state) && old.state != "":
				case key == "--server" && value == prodOrigin:
				case key == "--portal" && value == "https://trydotway.com":
				case key == "--agent" && (p.legacy(value, "dotway-agent.exe") || strings.EqualFold(value, target)):
					// Early builds wrote the path of their own Agent here.
					args[i] = target
				default:
					return old, errors.New("unsupported Desktop startup override")
				}
			}
			args[0] = filepath.Join(p.machine, "dotway.exe")
			next.desktop = windows.ComposeCommandLine(args)
		}
	}
	if args, err := windows.DecomposeCommandLine(old.tray); old.tray != "" && err == nil && len(args) > 0 && p.legacy(args[0], "dotway-tray.exe") {
		next.tray = ""
	}
	return next, nil
}

type msiEdit struct {
	key                 registry.Key
	name, before, after string
}

func msiString(key registry.Key, name string) (string, error) {
	if key == 0 {
		return "", nil
	}
	s, typ, err := key.GetStringValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	if err != nil || typ != registry.SZ {
		return "", fmt.Errorf("invalid %s registration", name)
	}
	return s, nil
}
func (e msiEdit) change(from, to string) error {
	current, err := msiString(e.key, e.name)
	if err != nil {
		return err
	}
	if current != from {
		return errors.New("startup changed during migration")
	}
	if to == "" {
		return e.key.DeleteValue(e.name)
	}
	return e.key.SetStringValue(e.name, to)
}
func msiApply(edits []msiEdit) error {
	var applied []msiEdit
	for _, e := range edits {
		if e.before == e.after {
			continue
		}
		if err := e.change(e.before, e.after); err != nil {
			for i := len(applied) - 1; i >= 0; i-- {
				v := applied[i]
				err = errors.Join(err, v.change(v.after, v.before))
			}
			return err
		}
		applied = append(applied, e)
	}
	return nil
}
func msiRead(config, run registry.Key) (v msiValues, err error) {
	for _, item := range []struct {
		k    registry.Key
		name string
		out  *string
	}{
		{config, "BinaryPath", &v.binary}, {config, "StateDir", &v.state}, {config, "ServerURL", &v.server},
		{run, windowsRunValueName, &v.agent}, {run, "dotway", &v.desktop}, {run, "Dotway Tray", &v.tray},
	} {
		*item.out, err = msiString(item.k, item.name)
		if err != nil {
			return v, err
		}
	}
	return v, nil
}
func msiEdits(config, run registry.Key, old, next msiValues) []msiEdit {
	return []msiEdit{
		{run, windowsRunValueName, old.agent, next.agent},
		{run, "dotway", old.desktop, next.desktop},
		{run, "Dotway Tray", old.tray, next.tray},
		{config, "BinaryPath", old.binary, next.binary},
	}
}

// AdoptMachineInstallation updates only the current user after a machine install.
func AdoptMachineInstallation() error {
	files, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFilesX64, 0)
	if err != nil {
		return err
	}
	local, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return err
	}
	roaming, err := windows.KnownFolderPath(windows.FOLDERID_RoamingAppData, 0)
	if err != nil {
		return err
	}
	paths := msiPaths{filepath.Join(files, "Dotway"), filepath.Join(local, "Programs"), filepath.Join(roaming, "Dotway")}
	exe, err := os.Executable()
	if err != nil || !strings.EqualFold(exe, filepath.Join(paths.machine, "dotway-agent.exe")) {
		return errors.New("expected the installed Dotway Agent")
	}
	access := uint32(registry.QUERY_VALUE | registry.SET_VALUE)
	open := func(path string) (registry.Key, error) {
		key, err := registry.OpenKey(registry.CURRENT_USER, path, access)
		if errors.Is(err, registry.ErrNotExist) {
			return 0, nil
		}
		return key, err
	}
	config, err := open(windowsConfigKeyPath)
	if err != nil {
		return err
	}
	if config != 0 {
		defer config.Close()
	}
	run, err := open(windowsRunKeyPath)
	if err != nil {
		return err
	}
	if run != 0 {
		defer run.Close()
	}
	old, err := msiRead(config, run)
	if err != nil {
		return err
	}
	next, err := paths.plan(old)
	if err != nil || next == old {
		return err
	}
	if windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("launch Dotway as the normal Windows user to upgrade")
	}
	// A stopped Agent must stay stopped. Do not use the CLI's disconnect/connect
	// commands here: they would rewrite the user's saved intent.
	pid, pidErr := readRunningPID()
	running := old.binary != next.binary && pidErr == nil && processMatches(pid, old.binary)
	if running {
		var theirSession, ourSession uint32
		if windows.ProcessIdToSessionId(pid, &theirSession) != nil || windows.ProcessIdToSessionId(uint32(os.Getpid()), &ourSession) != nil || theirSession != ourSession {
			return errors.New("previous Agent belongs to a different Windows session")
		}

	}
	if err = msiApply(msiEdits(config, run, old, next)); err != nil {
		return err
	}
	if running {
		// Write all entries before stopping the previous process. Registry
		// failures must not take a connected device offline.
		if err = stopRegistered(Config{BinaryPath: old.binary, StateDir: old.state, ServerURL: old.server}, pid); err == nil {
			err = startRegistered(Config{BinaryPath: exe, StateDir: old.state, ServerURL: old.server})
		}
		if err != nil {
			return errors.Join(err, msiApply(msiEdits(config, run, next, old)))
		}
	}
	return nil
}
