package safeurl

import "testing"

func TestValidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  string
		ok   bool
	}{
		{"https", "https://mcp.example.test/portal", true},
		{"loopback", "http://127.0.0.1:28792/portal", true},
		{"credentials", "https://user:secret@example.test/", false},
		{"file", "file:///tmp/x", false},
		{"javascript", "javascript:alert(1)", false},
		{"empty", "", false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Validate(tc.raw)
			if (err == nil) != tc.ok {
				t.Fatalf("Validate(%q) err=%v want_ok=%v", tc.raw, err, tc.ok)
			}
		})
	}
}
