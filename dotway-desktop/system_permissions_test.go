package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"dotway.dev/desktop/internal/agentctl"
)

func TestSystemPermissionStates(t *testing.T) {
	report := func(current, granted, restart bool) *agentctl.Permissions {
		return &agentctl.Permissions{Current: current, Items: []agentctl.PermissionItem{{ID: "screen_recording", Granted: granted, RestartRequired: restart}}}
	}
	for name, tc := range map[string]struct {
		report    *agentctl.Permissions
		state     string
		attention bool
	}{
		"granted":      {report(true, true, false), permissionGranted, false},
		"missing":      {report(true, false, false), permissionNotGranted, true},
		"restart":      {report(true, true, true), permissionGranted, true},
		"old granted":  {report(false, true, false), permissionUnknown, false},
		"old missing":  {report(false, false, false), permissionUnknown, false},
		"old, restart": {report(false, true, true), permissionUnknown, false},
	} {
		list := systemPermissions(tc.report)
		if len(list) != 1 || list[0].State != tc.state || permissionsAttention(list) != tc.attention {
			t.Errorf("%s: %+v", name, list)
		}
	}
	// GNOME: the Agent asks, so a request on the screen or a switch that is off
	// is no warning.
	gnome := func(item agentctl.PermissionItem) []SystemPermission {
		item.ID = "screen_recording"
		return systemPermissions(&agentctl.Permissions{System: "gnome", Current: true, Items: []agentctl.PermissionItem{item}})
	}
	since := time.Date(2026, 12, 31, 8, 35, 47, 0, time.UTC)
	for name, tc := range map[string]struct {
		item      agentctl.PermissionItem
		want      SystemPermission
		attention bool
	}{
		"granted": {agentctl.PermissionItem{Granted: true, Since: since}, SystemPermission{State: permissionGranted, Since: "2026-12-31T08:35:47Z"}, false},
		"refused": {agentctl.PermissionItem{Last: "declined"}, SystemPermission{State: permissionNotGranted, Last: "declined"}, true},
		"asking":  {agentctl.PermissionItem{Pending: "badge"}, SystemPermission{State: permissionNotGranted, Pending: "badge"}, false},
		"off":     {agentctl.PermissionItem{Blocked: "computer_use_off"}, SystemPermission{State: permissionNotGranted, Blocked: "computer_use_off"}, false},
	} {
		tc.want.ID, tc.want.System = "screen_recording", "gnome"
		if list := gnome(tc.item); len(list) != 1 || list[0] != tc.want || permissionsAttention(list) != tc.attention {
			t.Errorf("GNOME %s: %+v", name, list)
		}
	}
	both := systemPermissions(&agentctl.Permissions{System: "gnome", Current: true, Items: []agentctl.PermissionItem{
		{ID: "screen_recording", Granted: true}, {ID: remoteInput},
	}})
	if len(both) != 2 || permissionsAttention(both) {
		t.Errorf("a missing input permission is a warning: %+v", both)
	}
	both = systemPermissions(&agentctl.Permissions{System: "gnome", Current: true, Items: []agentctl.PermissionItem{
		{ID: remoteInput, Granted: true, Devices: []string{"mouse", "keyboard"}, Clipboard: true},
	}})
	if both[0].Devices != "mouse,keyboard" || !both[0].Clipboard {
		t.Errorf("%+v", both)
	}
	// Chosen apps are a permission and no fault; an old answer says neither.
	chosen := &agentctl.Permissions{Current: true, Items: []agentctl.PermissionItem{{ID: "accessibility", Granted: true, Limited: true, Setting: "app_protection_override"}}}
	if list := systemPermissions(chosen); list[0].State != permissionGranted || !list[0].Limited || list[0].Setting == "" || permissionsAttention(list) {
		t.Errorf("chosen apps: %+v", list)
	}
	chosen.Current = false
	if list := systemPermissions(chosen); list[0].State != permissionUnknown || list[0].Limited {
		t.Errorf("old answer about chosen apps: %+v", list)
	}
	chosen.Current, chosen.Items[0].Granted = true, false
	if list := systemPermissions(chosen); list[0].State != permissionNotGranted || list[0].Limited || !permissionsAttention(list) {
		t.Errorf("limited without a permission: %+v", list)
	}
	if len(agentPermissions("windows")) != 0 || len(agentPermissions("linux")) != 0 || len(agentPermissions("darwin")) != 2 {
		t.Error("permissions on the wrong system")
	}
}

func TestMacAgentPath(t *testing.T) {
	app := filepath.Join(t.TempDir(), "Dotway.app", "Contents")
	helper := macAgentPath(filepath.Join(app, "MacOS", "dotway"))
	if want := filepath.Join(app, "Helpers", "Dotway Agent.app", "Contents", "MacOS", "dotway-agent"); helper != want {
		t.Fatalf("%q", helper)
	}
	if isRegular(helper) {
		t.Fatal("missing program accepted")
	}
	if err := os.MkdirAll(filepath.Dir(helper), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helper, nil, 0o755); err != nil || !isRegular(helper) {
		t.Fatal(err)
	}
}

// Every text of the permission page is in the Vietnamese catalog.
func TestPermissionTextsAreTranslated(t *testing.T) {
	catalog, err := os.ReadFile("frontend/src/i18n.ts")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("frontend/src/main.ts")
	if err != nil {
		t.Fatal(err)
	}
	page := string(source)
	page = page[strings.Index(page, "const permissionTexts"):strings.Index(page, "function updateSettings()")]
	found := regexp.MustCompile(`(?:t\(|name: |description: |open: |again: |label: |steps: |title: |sectionHeader\("Permissions", )"([^"]+)"`).FindAllStringSubmatch(page, -1)
	service, err := os.ReadFile("system_permissions.go")
	if err != nil {
		t.Fatal(err)
	}
	sentences, _, _ := strings.Cut(string(service), "// RestartAgent")
	for _, sentence := range regexp.MustCompile(`(?:return|errors\.New\()\s*"([A-Z][^"]+\.)"`).FindAllStringSubmatch(sentences, -1) {
		if !strings.Contains(page, `label: "`+sentence[1]+`"`) {
			t.Errorf("the page does not know %q", sentence[1])
		}
	}
	if len(found) < 45 {
		t.Fatalf("found only %d texts", len(found))
	}
	for _, match := range found {
		if !strings.Contains(string(catalog), "  \""+match[1]+"\":") {
			t.Errorf("no Vietnamese text for %q", match[1])
		}
	}
}
