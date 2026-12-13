package computer

import "testing"

func TestParseKeyChord(t *testing.T) {
	for in, want := range map[string]string{
		"Enter": "enter", "return": "enter", "ctrl+t": "ctrl+t", "Ctrl+Shift+Tab": "ctrl+shift+tab",
		"f12": "f12", "cmd+s": "meta+s", "alt+f4": "alt+f4", "esc": "escape", "ctrl+a": "ctrl+a",
		"shift+=": "shift+equal", "pgdn": "pagedown", "ctrl+-": "ctrl+minus",
	} {
		chord, err := ParseKeyChord(in)
		if err != nil || chord.String() != want {
			t.Fatalf("%q -> %q, %v; want %q", in, chord.String(), err, want)
		}
	}
	for _, bad := range []string{"", "ctrl+", "ctrl", "ctrl+ctrl+a", "hyper+a", "f25", "ctrl+shift", "abc"} {
		if _, err := ParseKeyChord(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestScopeIdentityStable(t *testing.T) {
	a, b := ScopeIdentity("windows", `c:\excel.exe`), ScopeIdentity("windows", `c:\excel.exe`)
	if a != b || len(a) != 32 || a == ScopeIdentity("windows", `c:\other.exe`) {
		t.Fatalf("scope identity=%s %s", a, b)
	}
}
