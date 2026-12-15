package main

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dotway.dev/desktop/internal/agentctl"
)

// Remembered application suggestions are preferences only; they never grant
// Computer Use (FR-043: the Portal switch grants it).
func TestRememberedScopeIsPreferenceOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ui.json")
	key := strings.Repeat("ab", 32)
	prefs := &PreferenceStore{path: path, current: defaultPreferences()}
	if err := prefs.rememberScope(key, true); err != nil {
		t.Fatal(err)
	}
	reopened := &PreferenceStore{path: path}
	if err := reopened.load(); err != nil {
		t.Fatal(err)
	}
	defaults := reopened.Get().ScopeDefaults
	if !slices.Contains(defaults[:], key) {
		t.Fatal("remembered suggestion was not retained")
	}
	if err := reopened.rememberScope(key, false); err != nil {
		t.Fatal(err)
	}
	defaults = reopened.Get().ScopeDefaults
	if slices.Contains(defaults[:], key) {
		t.Fatal("forgotten suggestion was retained")
	}
}

// T614: the window explains the Portal switch, shows the local kill switch
// and links to the Portal; the per-application approval list is gone.
func TestComputerUsePanelShowsKillSwitchAndPortalLink(t *testing.T) {
	activity := agentctl.DesktopActivityPage{}
	page := buildComputerUsePage(activity, nil, true, nil, "https://portal-uat.trydotway.com", "p:")
	html, err := renderComputerUsePage(page)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Local kill switch", "turns Computer Use on or off for this computer in the Dotway Portal",
		`data-action="portal"`, `data-action="block"`, "Not blocked", "Nobody can turn it back on remotely"} {
		if !strings.Contains(html, want) {
			t.Fatalf("panel missing %q", want)
		}
	}
	for _, gone := range []string{"Allowed applications", "data-action=\"approve", "data-action=\"revoke", "Clear session approvals", `data-action="settings"`} {
		if strings.Contains(html, gone) {
			t.Fatalf("panel still shows %q", gone)
		}
	}
	blocked := buildComputerUsePage(activity, nil, false, nil, "", "p:")
	html, _ = renderComputerUsePage(blocked)
	if !blocked.LocalBlocked || !strings.Contains(html, "Blocked on this computer") || !strings.Contains(html, `data-action="settings"`) ||
		strings.Contains(html, `data-action="block"`) || strings.Contains(html, `data-action="portal"`) {
		t.Fatalf("blocked panel wrong: %+v", blocked)
	}
}

// An unreadable local status must not offer a block/allow control as if the
// state were known.
func TestComputerUsePanelStatusErrorOffersNoSwitch(t *testing.T) {
	page := buildComputerUsePage(agentctl.DesktopActivityPage{}, nil, true, errors.New("agent not installed"), "https://portal.example", "p:")
	html, _ := renderComputerUsePage(page)
	if !strings.Contains(html, "status is unavailable") || strings.Contains(html, `data-action="block"`) || strings.Contains(html, `data-action="settings"`) {
		t.Fatalf("status error panel: %s", html)
	}
}

func TestPortalDevicesURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://portal-uat.trydotway.com":     "https://portal-uat.trydotway.com/devices",
		"https://portal.example/app/?x=1#frag": "https://portal.example/app/devices",
		"":                                     "",
		"javascript:alert(1)":                  "",
		"file:///etc/passwd":                   "",
		"https://user:pass@portal.example":     "",
	} {
		if got := portalDevicesURL(in); got != want {
			t.Errorf("portalDevicesURL(%q) = %q, want %q", in, got, want)
		}
	}
}
