package computer

import "testing"

func TestParseKeyChordPlatformShortcutRequiresMacOptIn(t *testing.T) {
	input, err := ParseKeyChord("ctrl+shift+t")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		platform string
		override bool
		want     Modifier
	}{
		{"darwin", true, ModMeta | ModShift},
		{"darwin", false, ModCtrl | ModShift},
		{"linux", true, ModCtrl | ModShift},
		{"windows", true, ModCtrl | ModShift},
	} {
		got := input.PlatformShortcut(tc.platform, tc.override)
		if got.Key != "t" || got.Mods != tc.want {
			t.Errorf("platform=%s, override=%v: got %+v, want flags %d", tc.platform, tc.override, got, tc.want)
		}
	}
}
