package computer

import (
	"path"
	"strings"
)

// SystemPermission is a permission that only the person at the computer can
// give, in the settings of the operating system.
type SystemPermission string

// Computer Use on macOS needs exactly these two. Clicks and keys go through
// CGEventPost, which Accessibility covers, and Dotway never listens to the
// keyboard, so Input Monitoring is not asked for. Neither is Full Disk Access:
// macOS itself asks about a protected folder when a tool first opens it.
const (
	PermissionScreenRecording SystemPermission = "screen_recording"
	PermissionAccessibility   SystemPermission = "accessibility"
)

// PermissionRemoteInput is mouse and keyboard on GNOME Wayland, given in its
// Remote Desktop dialog. macOS does not have it.
const PermissionRemoteInput SystemPermission = "remote_input"

// SystemPermissions is what macOS answered, never what somebody pressed.
type SystemPermissions struct {
	ScreenRecording bool `json:"screen_recording"`
	// Accessibility is true when macOS lets the Agent control all apps or at
	// least the ones that the person chose. ControlScope tells which.
	Accessibility  bool           `json:"accessibility"`
	ControlScope   ControlScope   `json:"control_scope,omitempty"`
	ControlSetting ControlSetting `json:"control_setting,omitempty"`
}

// Limited is true for a permission that the person gave for single apps only.
func (s SystemPermissions) Limited(permission SystemPermission) bool {
	return permission == PermissionAccessibility && s.Accessibility && s.ControlScope == ControlChosenApps
}

func (s SystemPermissions) Granted(permission SystemPermission) bool {
	switch permission {
	case PermissionScreenRecording:
		return s.ScreenRecording
	case PermissionAccessibility:
		return s.Accessibility
	}
	return false
}

// agentBundle returns the bundle whose main program this is.
func agentBundle(program string) string {
	contents, ok := strings.CutSuffix(path.Dir(program), "/MacOS")
	if !ok || path.Base(contents) != "Contents" {
		return ""
	}
	bundle := path.Dir(contents)
	if path.Ext(bundle) != ".app" || path.Base(program) != "dotway-agent" || path.Base(path.Dir(bundle)) != "Helpers" {
		return ""
	}
	return bundle
}
