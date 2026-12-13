package xray

import (
	"testing"
	"time"
)

func TestLeaseIsolation(t *testing.T) {
	r := New(Config{Enabled: true, WriteEnabled: true, LockTTL: 10 * time.Second})
	acquired, err := r.Session("acquire", "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	sc := acquired["structuredContent"].(map[string]any)
	id := sc["session_id"].(string)
	if _, err := r.Session("renew", id, "bob"); err == nil {
		t.Fatal("expected actor isolation")
	}
	if _, err := r.Session("release", id, "alice"); err != nil {
		t.Fatal(err)
	}
}

func TestValidateURL(t *testing.T) {
	if _, err := ValidateURL("https://example.com/path"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"file:///etc/passwd", "https://user:pass@example.com/", "javascript:alert(1)"} {
		if _, err := ValidateURL(bad); err == nil {
			t.Fatalf("expected reject %s", bad)
		}
	}
}
