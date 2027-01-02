package computer

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ControlScope is how far macOS lets this program read and control others.
type ControlScope string

const (
	ControlNone ControlScope = "none"
	// ControlChosenApps: since macOS 27.3 the person can choose single apps.
	// macOS then drops every event that is posted for the whole system, also
	// while a chosen app is in front, and says nothing about it.
	ControlChosenApps ControlScope = "chosen_apps"
	ControlAllApps    ControlScope = "all_apps"
)

// InputScopeReporter is a desktop on which the system can limit input.
type InputScopeReporter interface {
	InputScope() ControlScope
}

// ErrAppNotAllowed: the person did not choose this app for Dotway Agent. That
// is their decision; Dotway neither works around it nor asks for more.
var ErrAppNotAllowed = fmt.Errorf("%w: %w: macOS has not confirmed control of this app. If Ask First appears, respond on the Mac and retry. Otherwise review Dotway Agent in Privacy & Security", ErrUnavailable, ErrConsentRequired)

// axAppNotAllowed is kAXErrorAPIDisabled. A trusted program gets it for an app
// that the person did not choose.
const axAppNotAllowed = -25211

// trustOptions builds the one-key legacy request or two-key per-target
// request. A missing target may never silently become a global probe.
func trustOptions(promptKey, targetKey, no, yes, target uintptr, prompt bool) (keys, values [2]uintptr, count int) {
	if promptKey == 0 || no == 0 || yes == 0 || (target != 0 && targetKey == 0) || (target == 0 && !prompt) {
		return
	}
	keys[0], values[0], count = promptKey, no, 1
	if prompt {
		values[0] = yes
	}
	if target != 0 {
		keys[1], values[1], count = targetKey, target, 2
	}
	return
}

// controlScope judges the answers of macOS. allApps is nil before macOS 27.3,
// which knows no single apps. mayPost is the right to post events for the
// whole system; without it nothing here counts as full control.
func controlScope(trusted bool, allApps *bool, mayPost bool) ControlScope {
	switch {
	case !trusted:
		return ControlNone
	case allApps == nil && mayPost, allApps != nil && *allApps && mayPost:
		return ControlAllApps
	case allApps == nil:
		return ControlNone
	}
	return ControlChosenApps
}

// A fresh probe may contradict cached global trust after revocation.
// Never manufacture an app grant from the probe. A disagreement blocks
// the old route until the live process catches up or restarts.
func usableControlScope(held ControlScope, probe *SystemPermissions) ControlScope {
	if probe != nil && (!probe.Accessibility || probe.ControlScope != held) {
		return ControlNone
	}
	return held
}

// ControlSetting is the page of System Settings that holds the permission to
// control other apps. Its name changed twice.
type ControlSetting string

const (
	SettingAccessibility      ControlSetting = "accessibility"
	SettingDeviceControl      ControlSetting = "device_control"          // macOS 27.0 to 27.2
	SettingProtectionOverride ControlSetting = "app_protection_override" // macOS 27.3 and later
)

// controlSetting goes by the version, such as "27.3.1". An unknown version
// keeps the oldest name unless macOS already answers for single apps.
func controlSetting(version string, singleApps bool) ControlSetting {
	parts := strings.SplitN(version, ".", 3)
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		major = 0
	}
	minor := 0
	if len(parts) > 1 {
		minor, _ = strconv.Atoi(parts[1])
	}
	switch {
	case singleApps, major > 27, major == 27 && minor >= 3:
		return SettingProtectionOverride
	case major == 27:
		return SettingDeviceControl
	}
	return SettingAccessibility
}

var errPointerElsewhere = errors.New("another window covers this point")

// SystemShortcut tells whether a chord belongs to the system and not to the
// window in front. On macOS Command is the ordinary shortcut key of every app,
// so only what leaves the window or the app, or touches the session, counts:
// switching and quitting apps, Spotlight, screenshots, Mission Control, input
// sources, lock, log out and force quit. Command together with Option or
// Control stays with the system, because most of those are there.
func SystemShortcut(platform string, c KeyChord) bool {
	if c.Mods&ModAlt != 0 && (c.Key == "tab" || c.Key == "escape") || c.Mods&ModCtrl != 0 && c.Key == "escape" {
		return true
	}
	if platform != "darwin" {
		return c.Mods&ModMeta != 0
	}
	function := len(c.Key) > 1 && c.Key[0] == 'f' && c.Key[1] >= '0' && c.Key[1] <= '9'
	if c.Mods&ModMeta != 0 {
		if c.Mods&^(ModMeta|ModShift) != 0 || function {
			return true
		}
		switch c.Key {
		case "q", "h", "m", "tab", "space", "backquote", "escape":
			return true
		case "3", "4", "5", "6":
			return c.Mods&ModShift != 0
		}
		return false
	}
	if c.Mods&ModCtrl != 0 {
		switch c.Key {
		case "left", "right", "up", "down", "space":
			return true
		}
		return function || len(c.Key) == 1 && c.Key[0] >= '0' && c.Key[0] <= '9'
	}
	return c.Key == "f11"
}
