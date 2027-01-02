package contracts

import (
	"runtime"
	"slices"
	"testing"
)

func offered(name string) bool {
	return slices.ContainsFunc(ComputerExtensions(), func(t Tool) bool { return t.Name == name })
}

// Questions are offered with their setting: on Windows and macOS, and on Linux
// in a Wayland session of a build that has the badge for it.
func TestBadgeQuestionsPerPlatform(t *testing.T) {
	all := []string{"desktop.ask_user", "desktop.ask_user_status", "desktop.ask_user_cancel"}
	for _, tc := range []struct{ setting, wayland string }{{"", ""}, {"1", ""}, {"", "wayland-0"}, {"1", "wayland-0"}} {
		t.Setenv("DOTWAY_BADGE_PROMPT_ENABLED", tc.setting)
		t.Setenv("WAYLAND_DISPLAY", tc.wayland)
		t.Setenv("XDG_SESSION_TYPE", "")
		t.Setenv("DOTWAY_MCP_UPDATE_ENABLED", "1")
		t.Setenv("DOTWAY_MCP_UPDATE_EXECUTION_ENABLED", "1")
		want := tc.setting == "1" && (runtime.GOOS == "windows" || runtime.GOOS == "darwin" || waylandBuild && tc.wayland != "")
		for _, name := range all {
			if offered(name) != want {
				t.Errorf("%s %+v: %s offered=%v", runtime.GOOS, tc, name, !want)
			}
		}
		// Spec 023 handles updates on the existing connection. Even the old
		// opt-in flags must not expose a separate update tool.
		for _, name := range []string{"desktop.request_update", "desktop.update_status"} {
			if offered(name) {
				t.Errorf("%s %+v: unexpected tool %s", runtime.GOOS, tc, name)
			}
		}
		if !offered("desktop.use") || !offered("desktop.capabilities") {
			t.Errorf("%+v: other tools are missing", tc)
		}
	}
}
