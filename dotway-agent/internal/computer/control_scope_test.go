package computer

import (
	"errors"
	"strings"
	"testing"
)

func TestControlScopeFailsClosed(t *testing.T) {
	yes, no := true, false
	for name, tc := range map[string]struct {
		trusted bool
		allApps *bool
		mayPost bool
		want    ControlScope
	}{
		"nothing":                           {false, nil, false, ControlNone},
		"events only":                       {false, nil, true, ControlNone},
		"before 27.3, both":                 {true, nil, true, ControlAllApps},
		"before 27.3, no events":            {true, nil, false, ControlNone},
		"27.3, not trusted":                 {false, &no, false, ControlNone},
		"27.3, not trusted, odd":            {false, &yes, true, ControlNone},
		"27.3, chosen apps":                 {true, &no, false, ControlChosenApps},
		"27.3, chosen apps, events allowed": {true, &no, true, ControlChosenApps},
		"27.3, all apps":                    {true, &yes, true, ControlAllApps},
		"27.3, all apps, no events":         {true, &yes, false, ControlChosenApps},
	} {
		if got := controlScope(tc.trusted, tc.allApps, tc.mayPost); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
	if !errors.Is(ErrAppNotAllowed, ErrConsentRequired) || !errors.Is(ErrAppNotAllowed, ErrUnavailable) {
		t.Error("a refused app is a matter of consent")
	}
}

func TestControlSetting(t *testing.T) {
	for version, want := range map[string]ControlSetting{
		"14.6.1": SettingAccessibility, "15.0": SettingAccessibility, "26.6.2": SettingAccessibility,
		"27.0": SettingDeviceControl, "27": SettingDeviceControl, "27.2.1": SettingDeviceControl,
		"27.3": SettingProtectionOverride, "27.3.1": SettingProtectionOverride, "27.10": SettingProtectionOverride, "28.0": SettingProtectionOverride,
		"": SettingAccessibility, "new": SettingAccessibility,
	} {
		if got := controlSetting(version, false); got != want {
			t.Errorf("%q: %s, want %s", version, got, want)
		}
	}
	if controlSetting("", true) != SettingProtectionOverride {
		t.Error("macOS that answers for single apps has the new page")
	}
}

func TestSystemShortcut(t *testing.T) {
	check := func(platform string, system bool, chords string) {
		t.Helper()
		for _, text := range strings.Fields(chords) {
			chord, err := ParseKeyChord(text)
			if err != nil {
				t.Fatal(text, err)
			}
			if got := SystemShortcut(platform, chord); got != system {
				t.Errorf("%s %s: system=%v", platform, text, got)
			}
		}
	}
	// The window in front takes these.
	check("darwin", false, `cmd+c cmd+v cmd+x cmd+z cmd+a cmd+w cmd+s cmd+f cmd+l cmd+t cmd+r cmd+n cmd+o cmd+p cmd+b cmd+i cmd+u
		cmd+shift+z cmd+shift+v cmd+shift+t cmd+comma cmd+equal cmd+minus cmd+0 cmd+1 cmd+3 cmd+left cmd+shift+right cmd+up cmd+enter cmd+backspace
		cmd+bracketleft ctrl+a ctrl+e ctrl+k ctrl+tab ctrl+shift+tab enter tab escape left f5 shift+left alt+left alt+backspace`)
	// These leave the window or the app, or touch the session.
	check("darwin", true, `cmd+tab cmd+shift+tab cmd+space cmd+backquote cmd+q cmd+shift+q cmd+h cmd+m cmd+escape cmd+alt+escape
		cmd+ctrl+q cmd+alt+h cmd+alt+d cmd+ctrl+f cmd+ctrl+space cmd+alt+space cmd+shift+3 cmd+shift+4 cmd+shift+5 cmd+shift+6
		cmd+ctrl+shift+4 cmd+f5 cmd+alt+f5 ctrl+left ctrl+right ctrl+up ctrl+down ctrl+space ctrl+alt+space ctrl+1 ctrl+f2 ctrl+f3 f11 shift+f11`)
	// Elsewhere nothing changes: the Windows or Super key is the system's.
	for _, platform := range []string{"windows", "linux"} {
		check(platform, true, `win+r win+c win+shift+s win+left alt+tab alt+escape ctrl+escape ctrl+shift+escape`)
		check(platform, false, `ctrl+c ctrl+v ctrl+left ctrl+1 f11 alt+f4 ctrl+alt+delete`)
	}
}

func TestTrustRequestAndSilentCheck(t *testing.T) {
	for _, tc := range []struct {
		key, target uintptr
		prompt      bool
		count       int
		value       uintptr
	}{
		{0, 0, true, 1, 4}, {2, 9, true, 2, 4}, {2, 8, true, 2, 4}, {2, 9, false, 2, 3},
		{2, 8, false, 2, 3}, {0, 9, true, 0, 0}, {2, 0, false, 0, 0},
	} {
		k, v, n := trustOptions(1, tc.key, 3, 4, tc.target, tc.prompt)
		if n != tc.count || n > 0 && (k[0] != 1 || v[0] != tc.value) || n == 2 && (k[1] != tc.key || v[1] != tc.target) {
			t.Errorf("%+v got %v %v/%d", tc, k, v, n)
		}
	}
}

func TestProbeOnlyNarrowsInput(t *testing.T) {
	for _, held := range []ControlScope{ControlNone, ControlChosenApps, ControlAllApps} {
		if usableControlScope(held, nil) != held {
			t.Fatal("changed the live scope without a probe")
		}
		for _, seen := range []ControlScope{ControlNone, ControlChosenApps, ControlAllApps} {
			want := ControlNone
			if held == seen {
				want = held
			}
			probe := SystemPermissions{Accessibility: seen != ControlNone, ControlScope: seen}
			if got := usableControlScope(held, &probe); got != want {
				t.Errorf("held %s now %s got %s", held, seen, got)
			}
		}
	}
}
