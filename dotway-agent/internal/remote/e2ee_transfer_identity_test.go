package remote

import (
	"testing"

	"dotway.dev/agent/internal/engine"
)

// A device migrated from the previous Agent keeps an ID that is derived from
// its key in another way. It cannot take part in encrypted transfers, but that
// optional feature must never keep the Agent offline.
func TestRunnerStartsForMigratedDeviceWithoutE2EETransfer(t *testing.T) {
	native, err := LoadOrCreateIdentity(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	migrated := native
	migrated.DeviceID = legacyDeviceID(native.PublicKey)
	for name, tc := range map[string]struct {
		identity Identity
		env      string
		e2ee     bool
	}{
		"native identity":   {native, "", true},
		"migrated identity": {migrated, "", false},
		"invalid setting":   {native, "not-a-number", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DOTWAY_E2EE_TRANSFER_MAX_BYTES", tc.env)
			registry, err := engine.NewRegistry()
			if err != nil {
				t.Fatal(err)
			}
			runner, err := NewRunner(Config{ServerURL: "https://gateway.example.test", StateDir: t.TempDir()}, tc.identity, registry)
			if err != nil {
				t.Fatalf("Agent cannot start: %v", err)
			}
			if (runner.e2eeTransfers != nil) != tc.e2ee {
				t.Fatalf("E2EE available=%v, want %v", runner.e2eeTransfers != nil, tc.e2ee)
			}
		})
	}
}
