//go:build linux && !android

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/ospermissions"
	"dotway.dev/agent/internal/remote"
	platformservice "dotway.dev/agent/internal/service"
	"dotway.dev/agent/internal/tools"
)

const screenShareUsage = "use dotway computer-use screen, dotway computer-use screen ask or dotway computer-use screen forget"
const inputShareUsage = "use dotway computer-use input, dotway computer-use input ask or dotway computer-use input forget"

// inputShareCommand is the same for mouse and keyboard. The dialog of GNOME for
// them shares the display too, so one answer there can be both permissions.
func inputShareCommand(args []string, out io.Writer) error {
	action, stateDir, err := shareArguments(args, inputShareUsage)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	device, grant, used, had := computer.InputShareFile(tools.InputShareFile(stateDir))
	switch action {
	case "ask":
		if err := askNow(ctx, stateDir, computer.PermissionRemoteInput); err != nil {
			return err
		}
		fmt.Fprintln(out, "The badge asks now. Choose there what you allow. In the dialog of GNOME choose the display, turn Allow Remote Interaction on and press Share.")
	case "forget":
		view, _ := permissionDocument(stateDir, platformservice.Status{})
		if err := forgetInputPermission(ctx, stateDir); err != nil {
			return err
		}
		if !had && !view.Current {
			fmt.Fprintf(out, "Nothing was deleted: no input permission and no running Agent in %s. An Agent with another state directory needs --state-dir.\n", stateDir)
			return nil
		}
		if pictures := picturesFile(stateDir); grant.Pictures && pictures == "" {
			fmt.Fprintln(out, "The permission for the screen, mouse and keyboard is deleted"+deletedWhere(stateDir)+": one dialog had given it. The next picture or click asks for it on the badge.")
			return nil
		}
		fmt.Fprintln(out, "The input permission is deleted"+deletedWhere(stateDir)+". The next click or key asks for it on the badge.")
	default:
		if !had || grant.Devices == 0 {
			fmt.Fprintln(out, "No input permission is remembered. If this desktop needs one, the first click or key asks for it on the badge.\nAsk now: dotway computer-use input ask")
			return nil
		}
		clipboard := "no"
		if grant.Clipboard {
			clipboard = "yes, for text that the keyboard layout does not have"
		}
		pictures := "no, they have a permission of their own"
		if grant.Pictures {
			pictures = "yes, the same dialog of GNOME allowed them"
		}
		fmt.Fprintf(out, "Dotway may use on the display chosen in GNOME: %s.\nPictures of it: %s\nClipboard: %s\nDevice: %s\nSince: %s\nLast used: %s\nTake it back: dotway computer-use input forget\n",
			strings.Join(grant.Devices.Names(), " and "), pictures, clipboard, device, grant.Since.Local().Format(time.DateTime), used.Local().Format(time.DateTime))
	}
	return nil
}

// deletedWhere never claims more than what happened. While the screen is locked GNOME
// does not delete a consent for input; the running Agent repeats it later.
func deletedWhere(stateDir string) string {
	if computer.ShareLeftovers(stateDir) != 0 {
		return " here, so Dotway cannot use it any more; GNOME deletes its copy when the screen is unlocked and Dotway runs"
	}
	return ", here and in GNOME"
}

// picturesFile is the file of a permission for pictures alone, if there is one.
func picturesFile(stateDir string) string {
	path := tools.ScreenShareFile(stateDir)
	if _, _, _, ok := computer.ScreenShareFile(path); !ok {
		return ""
	}
	return path
}

func shareArguments(args []string, usage string) (action, stateDir string, err error) {
	action = "show"
	if len(args) > 0 && (args[0] == "ask" || args[0] == "forget") {
		action, args = args[0], args[1:]
	}
	set := flag.NewFlagSet("computer-use", flag.ContinueOnError)
	set.SetOutput(io.Discard)
	stateFlag := set.String("state-dir", "", "Dotway state directory")
	if set.Parse(args) != nil || set.NArg() != 0 {
		return "", "", usageError{usage}
	}
	stateDir, err = remote.ResolveStateDir(*stateFlag)
	return action, stateDir, err
}

func askNow(ctx context.Context, stateDir string, permission computer.SystemPermission) error {
	var refused *ospermissions.RequestError
	err := ospermissions.Ask(ctx, stateDir, permission)
	if errors.As(err, &refused) {
		return errors.New(screenAskRefusals[refused.Code])
	}
	return err
}

// screenShareCommand shows the consent that the person gave in the screen share
// dialog of GNOME, takes it back, or lets the running Agent ask for it now. It
// never gives one: that needs the badge and the dialog.
func screenShareCommand(args []string, out io.Writer) error {
	action, stateDir, err := shareArguments(args, screenShareUsage)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	switch action {
	case "ask":
		if err := askNow(ctx, stateDir, computer.PermissionScreenRecording); err != nil {
			return err
		}
		fmt.Fprintln(out, "The badge asks now. Choose there what you allow, then choose the display and press Share in the dialog of GNOME.")
	case "forget":
		_, _, _, had := computer.ScreenShareFile(tools.ScreenShareFile(stateDir))
		_, input, _, _ := computer.InputShareFile(tools.InputShareFile(stateDir))
		view, _ := permissionDocument(stateDir, platformservice.Status{})
		if err := forgetScreenPermission(ctx, stateDir); err != nil {
			return err
		}
		if input.Pictures {
			fmt.Fprintln(out, "The permission for the screen, mouse and keyboard is deleted"+deletedWhere(stateDir)+": one dialog had given it. The next picture or click asks for it on the badge.")
			return nil
		}
		if !had && !view.Current {
			// Never a false "deleted": another Agent may use another directory.
			fmt.Fprintf(out, "Nothing was deleted: no screen permission and no running Agent in %s. An Agent with another state directory needs --state-dir.\n", stateDir)
			return nil
		}
		fmt.Fprintln(out, "The screen permission is deleted"+deletedWhere(stateDir)+". The next picture asks for it on the badge.")
	default:
		device, since, used, ok := computer.ScreenShareFile(tools.ScreenShareFile(stateDir))
		if !ok {
			if with, grant, last, both := computer.InputShareFile(tools.InputShareFile(stateDir)); both && grant.Pictures {
				fmt.Fprintf(out, "Dotway may take pictures of the display chosen in GNOME, with the same permission as mouse and keyboard.\nDevice: %s\nSince: %s\nLast used: %s\nTake both back: dotway computer-use screen forget\n",
					with, grant.Since.Local().Format(time.DateTime), last.Local().Format(time.DateTime))
				return nil
			}
			fmt.Fprintln(out, "No screen permission is remembered. If this desktop needs one, the next picture asks for it on the badge.\nAsk now: dotway computer-use screen ask")
			return nil
		}
		fmt.Fprintf(out, "Dotway may take pictures of the display chosen in GNOME.\nDevice: %s\nSince: %s\nLast used: %s\nTake it back: dotway computer-use screen forget\n",
			device, since.Local().Format(time.DateTime), used.Local().Format(time.DateTime))
	}
	return nil
}

var screenAskRefusals = map[string]string{
	"already_granted":  "the permission is already there; dotway computer-use screen and dotway computer-use input show it",
	"computer_use_off": "Computer Use is off on this computer. Turn it on in the Dotway Portal first",
	"owner_unknown":    "this computer does not know its Dotway owner yet. Sign in again with dotway up",
	"locked":           "the screen is locked",
	"busy":             "the badge is busy with something else. Try again when it is done",
	"unavailable":      "this desktop shows no badge or no dialog for it now",
}

// forgetScreenPermission works without a running Agent. One that runs also
// ends a request on the screen and forgets the last answer, so that the next
// request is not held back by it.
func forgetScreenPermission(ctx context.Context, stateDir string) error {
	err := errors.Join(computer.ForgetScreenShareFile(ctx, tools.ScreenShareFile(stateDir)),
		computer.ForgetScreenShareFile(ctx, tools.WindowShareFile(stateDir)))
	if _, grant, _, ok := computer.InputShareFile(tools.InputShareFile(stateDir)); ok && grant.Pictures {
		err = errors.Join(err, computer.ForgetInputShareFile(ctx, tools.InputShareFile(stateDir)))
		if err == nil {
			err = tellAgent(ctx, stateDir, computer.PermissionRemoteInput) // it may hold an open session
		}
	}
	if err != nil {
		return err
	}
	return tellAgent(ctx, stateDir, computer.PermissionScreenRecording)
}

func forgetInputPermission(ctx context.Context, stateDir string) error {
	if err := computer.ForgetInputShareFile(ctx, tools.InputShareFile(stateDir)); err != nil {
		return err
	}
	return tellAgent(ctx, stateDir, computer.PermissionRemoteInput)
}

func tellAgent(ctx context.Context, stateDir string, permission computer.SystemPermission) error {
	// A stale heartbeat must not hide a running Agent. It may still hold
	// a live portal session after the restore file has been removed.
	_, working := platformservice.WorkingAgent(stateDir)
	view, ok := permissionDocument(stateDir, platformservice.Status{Running: working})
	if !working && (!ok || !view.Current || !slices.ContainsFunc(view.Items, func(i ospermissions.Item) bool { return i.ID == permission })) {
		return nil
	}
	err := ospermissions.Forget(ctx, stateDir, permission)
	if errors.Is(err, ospermissions.ErrAgentSilent) {
		if _, live := platformservice.WorkingAgent(stateDir); !live && !working {
			return nil // an offline profile has only its files
		}
	}
	return err
}
