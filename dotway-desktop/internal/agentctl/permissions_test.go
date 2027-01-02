package agentctl

import (
	"reflect"
	"testing"
)

func TestOwnershipPerSystem(t *testing.T) {
	for _, tc := range []struct {
		inPlace bool
		goos    string
		want    []string
	}{
		{false, "windows", []string{"--take-over"}},
		{false, "linux", []string{"--take-over"}},
		{true, "windows", []string{"--in-place"}},
		{true, "darwin", []string{"--in-place", "--take-over"}},
	} {
		if got := ownership(tc.inPlace, tc.goos); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%+v: %v", tc, got)
		}
	}
}

// The App runs the Agent it brings, and leaves the one of the command line.
func TestOtherAgent(t *testing.T) {
	own := "/Applications/Dotway.app/Contents/Helpers/Dotway Agent.app/Contents/MacOS/dotway-agent"
	for name, tc := range map[string]struct {
		managedBy, registered string
		want                  bool
	}{
		"same":            {"app", own, false},
		"earlier version": {"app", "/Applications/Dotway.app/Contents/MacOS/dotway-agent", true},
		"other copy":      {"app", "/Users/Person/Applications/Dotway.app/Contents/Helpers/Dotway Agent.app/Contents/MacOS/dotway-agent", true},
		"command line":    {"cli", "/Users/Person/.dotway/runtime/2/dotway-agent", false},
		"none":            {"none", "", false},
	} {
		if got := otherAgent(tc.managedBy, tc.registered, own); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
