package policy

import (
	"path/filepath"
	"testing"
)

// FR-045: the shell-surface policy is a local boolean, masked by default,
// persisted like the Computer Use kill switch and strictly typed.
func TestComputerUseShowShellPolicy(t *testing.T) {
	dir := t.TempDir()
	config, audit := filepath.Join(dir, "config.json"), filepath.Join(dir, "audit.jsonl")
	m, err := Open(config, audit)
	if err != nil {
		t.Fatal(err)
	}
	if m.Config().ComputerUseShowShell {
		t.Fatal("shell surfaces must default to masked")
	}
	if err := m.Set("computerUseShowShell", "yes"); err == nil {
		t.Fatal("non-boolean shell policy accepted")
	}
	if err := m.Set("computerUseShowShell", true); err != nil {
		t.Fatal(err)
	}
	m.Close()

	reopened, err := Open(config, audit)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if !reopened.Config().ComputerUseShowShell {
		t.Fatal("visible shell policy was not persisted")
	}
	if reopened.Config().ComputerUseBlocked {
		t.Fatal("shell policy changed the Computer Use kill switch")
	}

	parsed := parseConfig([]byte(`{"configVersion":1,"computerUseShowShell":"visible"}`))
	found := false
	for _, finding := range parsed.findings {
		found = found || (finding.Code == "invalid_type" && finding.Key == "computerUseShowShell")
	}
	if !found {
		t.Fatalf("mistyped shell policy was not reported: %+v", parsed.findings)
	}
	if parsed.cfg.ComputerUseShowShell {
		t.Fatal("mistyped shell policy was applied")
	}
}
