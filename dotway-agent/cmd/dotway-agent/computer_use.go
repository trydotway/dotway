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
	if len(args) == 2 && args[0] == "shell" {
		return computerUseShellCommand(args[1])
	}
	if len(args) != 1 {
		return errors.New("computer-use action is required: enable, disable, status, shell or scope-list")
	}
	manager, err := policy.Open(policy.DefaultConfigPath(), policy.DefaultAuditPath())
	if err != nil {
		return err
	}
	defer manager.Close()

	// Permission comes from the device owner's Computer Use switch in the
	// Dotway Portal. The local setting can only block it on this device.
	switch args[0] {
	case "enable":
		if err = manager.Set("computerUseBlocked", false); err == nil {
			err = manager.Set("computerUseEnabled", true)
		}
		if err != nil {
			return err
		}
		fmt.Println("Dotway Computer Use is no longer blocked on this device. The device owner turns it on or off in the Dotway Portal. Restart the background Agent to apply it.")
		return nil
	case "disable":
		if err = manager.Set("computerUseBlocked", true); err == nil {
			err = manager.Set("computerUseEnabled", false)
		}
		if err != nil {
			return err
		}
		fmt.Println("Dotway Computer Use is blocked on this device, even when it is turned on in the Dotway Portal. Restart the background Agent to apply it.")
		return nil
	case "status":
		if manager.Config().ComputerUseBlocked {
			fmt.Println("disabled")
		} else {
			fmt.Println("enabled")
		}
		return nil
	case "shell":
		if manager.Config().ComputerUseShowShell {
			fmt.Println("visible")
		} else {
			fmt.Println("masked")
		}
		return nil
	default:
		return fmt.Errorf("unknown computer-use action %q (use enable, disable, status or shell)", args[0])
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
