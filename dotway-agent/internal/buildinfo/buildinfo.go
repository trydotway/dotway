// Package buildinfo is the single source of the Dotway Agent identity shown
// by the CLI, get_config, diagnostics and the remote runtime metadata.
package buildinfo

import "dotway.dev/agent/internal/release"

const (
	Product   = "Dotway"
	Component = "dotway-agent"
)

// Version is the Dotway release version (release/dotway-release.json).
// Unstamped development builds derive "<stable>-dev" from the generated
// canonical release source. Release build invocations may stamp the selected
// canonical Stable or RC value with -ldflags.
var Version = release.DevelopmentVersion

// Build metadata is stamped separately from the version by an exact-source
// release build (BuildNumber, Revision and BuiltAt); it never appears inside
// Version. Development builds leave them empty.
var (
	BuildNumber = ""
	Revision    = ""
	BuiltAt     = ""
)

// Agent returns the human-readable component identity, e.g. "dotway-agent 2.0.0-dev".
func Agent() string { return Component + " " + Version }

// Details is the build metadata line shown beside the version, e.g.
// "build 1490 · 1479794c25ff · 2026-12-12T00:24:35+07:00". It is empty for
// development builds.
func Details() string {
	parts := make([]string, 0, 3)
	if BuildNumber != "" {
		parts = append(parts, "build "+BuildNumber)
	}
	if len(Revision) >= 12 {
		parts = append(parts, Revision[:12])
	}
	if BuiltAt != "" {
		parts = append(parts, BuiltAt)
	}
	out := ""
	for i, part := range parts {
		if i > 0 {
			out += " · "
		}
		out += part
	}
	return out
}
