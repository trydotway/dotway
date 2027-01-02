//go:build linux && !android && cgo && pipewire

package service

// The question badge of a Wayland session stays off until it is set, as on
// Windows and macOS.
var buildSettings = []string{"DOTWAY_BADGE_PROMPT_ENABLED"}
