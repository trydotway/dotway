package policy

import "testing"

func TestReservedWindowsComponent(t *testing.T) {
	for _, name := range []string{"NUL.txt", "NuL .txt", "LPT¹.txt", "com²", "lpt³.tar.gz", "COM9", "CONOUT$.log", "clock$.ini"} {
		if !reservedWindowsComponent(name) {
			t.Errorf("reserved name accepted: %q", name)
		}
	}
	for _, name := range []string{"file.NUL", "console.txt", "COM10.txt", "lpt-notes", "nulled.pdf"} {
		if reservedWindowsComponent(name) {
			t.Errorf("ordinary name denied: %q", name)
		}
	}
}
