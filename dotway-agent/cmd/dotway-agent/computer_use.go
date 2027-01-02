package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"dotway.dev/agent/internal/policy"
)

func computerUseCommand(args []string) error {
	set := flag.NewFlagSet("computer-use", flag.ContinueOnError)
	stateDir := set.String("state-dir", "", "Dotway Agent state directory")
	if err := set.Parse(args); err != nil {
		return err
	}
	args = set.Args()
	if len(args) > 0 && strings.HasPrefix(args[0], "scope-") {
		return computerScopeCommand(*stateDir, args)
	}
	if len(args) > 0 && args[0] == "screen" {
		return screenShareCommand(args[1:], os.Stdout)
	}
	if len(args) > 0 && args[0] == "input" {
		return inputShareCommand(args[1:], os.Stdout)
	}
	if len(args) == 2 && args[0] == "shell" {
		return computerUseShellCommand(args[1])
	}
	if len(args) != 1 {
		return errors.New("computer-use action is required: disable, status, status-json, shell or scope-list")
	}
	manager, err := policy.Open(policy.DefaultConfigPath(), policy.DefaultAuditPath())
	if err != nil {
		return err
	}
	defer manager.Close()

	// Computer Use has one versioned per-device state. Direct CLI may stop it
	// immediately, but re-enable is an explicit owner action in Portal or App.
	switch args[0] {
	case "enable":
		return errors.New("Computer Use can only be re-enabled by the device owner in the Dotway Portal or Desktop App")
	case "disable":
		if _, err = policy.SetLocalComputerUseState(false, "local_stop"); err != nil {
			return err
		}
		fmt.Println("Dotway Computer Use is disabled immediately on this device. The disabled revision will synchronize to the Portal.")
		return nil
	case "app-enable", "app-disable":
		enabled := args[0] == "app-enable"
		if _, err = policy.SetLocalComputerUseState(enabled, "app"); err != nil {
			return err
		}
		if enabled {
			fmt.Println("enabled")
		} else {
			fmt.Println("disabled")
		}
		return nil
	case "status":
		if policy.ComputerUseEnabled() {
			fmt.Println("enabled")
		} else {
			fmt.Println("disabled")
		}
		return nil
	case "status-json":
		state, ok, stateErr := policy.ReadComputerUseState()
		if stateErr != nil {
			return stateErr
		}
		if !ok {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"enabled": policy.ComputerUseEnabled(), "source": "legacy", "sync_status": "migration_required",
			})
		}
		return json.NewEncoder(os.Stdout).Encode(state)
	case "shell":
		if manager.Config().ComputerUseShowShell {
			fmt.Println("visible")
		} else {
			fmt.Println("masked")
		}
		return nil
	default:
		return fmt.Errorf("unknown computer-use action %q (use disable, status, status-json or shell)", args[0])
	}
}

// computerUseShellCommand sets the FR-045 shell-surface policy on this device:
// "masked" (default) hides the taskbar/dock, wallpaper and desktop icons from
// scoped captures; "visible" shows them. They are never input targets.
func computerUseShellCommand(value string) error {
	var visible bool
	switch value {
	case "masked":
	case "visible":
		visible = true
	default:
		return fmt.Errorf("unknown shell surface policy %q (use masked or visible)", value)
	}
	manager, err := policy.Open(policy.DefaultConfigPath(), policy.DefaultAuditPath())
	if err != nil {
		return err
	}
	defer manager.Close()
	if err := manager.Set("computerUseShowShell", visible); err != nil {
		return err
	}
	if visible {
		fmt.Println("Scoped Computer Use captures now show the taskbar/dock, wallpaper and desktop icons on this device. They still cannot be clicked or typed into. Restart the background Agent to apply it.")
	} else {
		fmt.Println("Scoped Computer Use captures mask the taskbar/dock, wallpaper and desktop icons on this device. Restart the background Agent to apply it.")
	}
	return nil
}

func computerScopeCommand(_ string, args []string) error {
	// Per-application approval on the device was replaced by the owner's
	// device-level Computer Use switch in the Dotway Portal.
	action := strings.TrimPrefix(args[0], "scope-")
	switch action {
	case "list", "clear", "approve", "revoke":
	default:
		return errors.New("unrecognized local Computer Use scope action")
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]string{
		"error": "Per-application approval was replaced: the device owner turns Computer Use on for this device in the Dotway Portal",
	})
}
