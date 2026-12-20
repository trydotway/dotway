package policy

import (
	"errors"
	"strings"
	"testing"
)

func TestConfigRevisionCompareAndSetRejectsStaleWriter(t *testing.T) {
	m := testManager(t)
	initial := m.Revision()
	if !strings.HasPrefix(initial, "sha256:") {
		t.Fatalf("initial revision=%q", initial)
	}
	updated, err := m.SetIfRevision("telemetryEnabled", true, initial)
	if err != nil {
		t.Fatal(err)
	}
	if updated == initial || !strings.HasPrefix(updated, "sha256:") {
		t.Fatalf("revision was not advanced: before=%q after=%q", initial, updated)
	}
	current, err := m.SetIfRevision("telemetryEnabled", false, initial)
	if !errors.Is(err, ErrConfigRevisionConflict) {
		t.Fatalf("stale update err=%v", err)
	}
	if current != updated {
		t.Fatalf("conflict returned revision=%q want %q", current, updated)
	}
	if !m.Config().TelemetryEnabled {
		t.Fatal("stale writer changed committed configuration")
	}
	if got := m.SnapshotMap()["configRevision"]; got != updated {
		t.Fatalf("snapshot revision=%v want %q", got, updated)
	}
}

func TestConfigSetWithoutExpectedRevisionRemainsCompatible(t *testing.T) {
	m := testManager(t)
	before := m.Revision()
	if err := m.Set("fileReadLineLimit", 2048); err != nil {
		t.Fatal(err)
	}
	if m.Config().FileReadLineLimit != 2048 || m.Revision() == before {
		t.Fatalf("compatible Set did not commit: config=%+v revision=%q", m.Config(), m.Revision())
	}
}
