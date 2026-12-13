package policy

import (
	"testing"

	"dotway.dev/agent/internal/buildinfo"
)

// T061: get_config and the CLI must report the same Agent identity.
func TestConfigSnapshotReportsCurrentAgentVersion(t *testing.T) {
	m := testManager(t)
	if got := m.SnapshotMap()["version"]; got != buildinfo.Agent() {
		t.Fatalf("get_config version %v differs from CLI identity %q", got, buildinfo.Agent())
	}
}
