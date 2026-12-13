package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dotway.dev/agent/internal/remote"
	platformservice "dotway.dev/agent/internal/service"
)

func TestStoppedPendingEnrollmentStillRequiresSignIn(t *testing.T) {
	stubService(t, platformservice.Status{}, nil)
	for _, approval := range []string{"pending", "verified", "approved", ""} {
		t.Run(approval, func(t *testing.T) {
			state := t.TempDir()
			pair := remote.Pairing{Server: "https://gateway.example.test", DeviceID: "pc111111111111111111", RequestID: "pending-request", ApprovalStatus: approval}
			if err := remote.SavePairing(state, pair); err != nil {
				t.Fatal(err)
			}
			if err := remote.WriteLifecycle(state, "stopped", nil); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(state, "pending-enrollment.json"), []byte(`{"code":"ABC123DEF456"}`), 0600); err != nil {
				t.Fatal(err)
			}
			out, err := captureStdout(t, func() error { return status([]string{"--state-dir", state}) })
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err = json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatal(err)
			}
			expected := approval == "" || approval == "approved"
			if got["enrolled"] != expected {
				t.Fatalf("approval %q enrolled=%v", approval, got["enrolled"])
			}
			if strings.Contains(out, "ABC123DEF456") {
				t.Fatal("status exposed pending code")
			}
		})
	}
}
