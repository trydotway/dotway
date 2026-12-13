//go:build windows

package computer

import (
	"os"
	"testing"
)

func TestNativeStartAppsAUMIDLookup(t *testing.T) {
	app := os.Getenv("DOTWAY_NATIVE_AUMID_APP")
	if app == "" {
		t.Skip("set DOTWAY_NATIVE_AUMID_APP to an exact Start-menu display name")
	}
	id, err := startAppsAUMIDLookup(t.Context(), app)
	if err != nil {
		t.Fatalf("startAppsAUMIDLookup(%q): %v", app, err)
	}
	if !validWindowsAppID(id) {
		t.Fatalf("lookup returned invalid AppID %q", id)
	}
	t.Logf("resolved %q to AppID %q", app, id)
}
