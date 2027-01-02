package main

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"time"

	"dotway.dev/desktop/internal/agentctl"
)

// SystemPermission is one permission that the person gives in the settings of
// the operating system. State is the answer of the system, never a click.
type SystemPermission struct {
	ID              string `json:"id"`
	State           string `json:"state"` // "granted", "not_granted" or "unknown"
	RestartRequired bool   `json:"restartRequired"`
	// Limited: granted, but only for the apps that the person chose there.
	Limited bool `json:"limited"`
	// Setting names the page of System Settings, which macOS 27 renamed.
	Setting string `json:"setting"`

	// System is "gnome" where the Agent asks on its badge and in the dialog of
	// GNOME, and empty where a list in the system settings decides.
	System  string `json:"system"`
	Pending string `json:"pending"` // "badge" or "system_dialog" while the person is asked
	Since   string `json:"since"`
	Last    string `json:"last"`    // how the last request ended without a permission
	Blocked string `json:"blocked"` // why nothing can be asked now

	Devices   string `json:"devices"`   // of remote_input: "mouse", or "mouse,keyboard"
	Clipboard bool   `json:"clipboard"` // text may go through the clipboard
	Together  bool   `json:"together"`  // one dialog gave it and the other one; they end together
}

// remoteInput is mouse and keyboard on GNOME Wayland. Pictures work without it,
// so its absence is no warning.
const remoteInput = "remote_input"

const (
	permissionGranted    = "granted"
	permissionNotGranted = "not_granted"
	permissionUnknown    = "unknown"
)

// agentPermissions are the ones that Dotway Agent needs on this system. Other
// systems have no such list.
func agentPermissions(goos string) []string {
	if goos == "darwin" {
		return []string{"screen_recording", "accessibility"}
	}
	return nil
}

func systemPermissions(reported *agentctl.Permissions) []SystemPermission {
	list := []SystemPermission{}
	if reported == nil || len(reported.Items) == 0 {
		for _, id := range agentPermissions(runtime.GOOS) {
			list = append(list, SystemPermission{ID: id, State: permissionUnknown})
		}
		return list
	}
	for _, item := range reported.Items {
		permission := SystemPermission{ID: item.ID, State: permissionNotGranted, System: reported.System, Setting: item.Setting}
		switch {
		case !reported.Current:
			// An old answer is no answer: the person may have changed it since.
			permission.State = permissionUnknown
		case item.Granted:
			permission.State, permission.RestartRequired, permission.Limited = permissionGranted, item.RestartRequired, item.Limited
			if !item.Since.IsZero() {
				permission.Since = item.Since.UTC().Format(time.RFC3339)
			}
			permission.Devices, permission.Clipboard = strings.Join(item.Devices, ","), item.Clipboard
			permission.Together = item.Together
		default:
			permission.Pending, permission.Last, permission.Blocked = item.Pending, item.Last, item.Blocked
		}
		list = append(list, permission)
	}
	return list
}

func permissionsAttention(list []SystemPermission) bool {
	return slices.ContainsFunc(list, func(p SystemPermission) bool {
		return p.State == permissionNotGranted && p.Pending == "" && p.Blocked == "" && p.ID != remoteInput || p.RestartRequired
	})
}

// WatchPermissions is called while Settings shows the permissions.
func (s *UIService) WatchPermissions(ctx context.Context) ([]SystemPermission, error) {
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	reported, err := s.controller.WatchPermissions(probe)
	if err != nil {
		return nil, err
	}
	return systemPermissions(&reported), nil
}

// OpenPermission opens the list of one permission in System Settings, or on
// GNOME lets the Agent ask on its badge. It never gives the permission.
func (s *UIService) OpenPermission(ctx context.Context, id string) error {
	if id != "screen_recording" && id != "accessibility" && id != remoteInput {
		return errors.New("unknown permission")
	}
	action, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := s.controller.OpenPermission(action, id)
	var refused *agentctl.PermissionRefused
	switch {
	case err == nil:
		return nil
	case errors.As(err, &refused):
		return errors.New(refusalText(refused.Code))
	case runtime.GOOS == "darwin":
		return errors.New("Connect Dotway first. Then macOS can list it.")
	}
	return errors.New("Connect Dotway first. Only the running Agent can ask you.")
}

func refusalText(code string) string {
	switch code {
	case "already_granted":
		return "The permission is already there."
	case "computer_use_off":
		return "Turn Computer Use on in the Dotway Portal first."
	case "locked":
		return "The screen is locked."
	case "owner_unknown":
		return "Sign in to Dotway again. This computer does not know its owner yet."
	case "busy":
		return "The badge is busy. Try again in a moment."
	}
	return "This desktop shows no badge or no dialog for it now."
}

// ForgetPermission takes back what GNOME remembers.
func (s *UIService) ForgetPermission(ctx context.Context, id string) error {
	if id != "screen_recording" && id != remoteInput {
		return errors.New("unknown permission")
	}
	action, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if s.controller.ForgetPermission(action, id) != nil {
		return errors.New("The permission could not be taken back. Press Stop on the badge or turn Computer Use off.")
	}
	return nil
}

// RestartAgent runs only after the person confirmed it in the window.
func (s *UIService) RestartAgent(ctx context.Context) error {
	action, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if s.controller.RestartAgent(action) != nil {
		return errors.New("The background Agent could not start. Open Diagnostics for the reason.")
	}
	return nil
}
