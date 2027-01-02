//go:build linux && !android && cgo && pipewire

package contracts

import (
	"os"
	"strings"
)

const waylandBuild = true

// waylandBadgePrompt offers the badge questions in a Wayland session, with the
// same setting as on Windows and macOS.
func waylandBadgePrompt() bool {
	return os.Getenv("DOTWAY_BADGE_PROMPT_ENABLED") == "1" &&
		(os.Getenv("WAYLAND_DISPLAY") != "" || strings.EqualFold(os.Getenv("XDG_SESSION_TYPE"), "wayland"))
}
