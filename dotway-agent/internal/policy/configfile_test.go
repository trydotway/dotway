package policy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// T063/T067: versioned configuration, validation and data integrity using
// isolated temporary files and synthetic values only.

func writeConfigFixture(t *testing.T, content string) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(dir, ".dotway-config-*"))
	if len(matches) != 0 {
		t.Fatalf("temporary config files left behind: %v", matches)
	}
}

func openAt(t *testing.T, path string) (*Manager, error) {
	t.Helper()
	m, err := Open(path, filepath.Join(filepath.Dir(path), "audit.jsonl"))
	if err == nil {
		t.Cleanup(func() { m.Close() })
	}
	return m, err
}

func TestNewConfigIsPrivateAndVersioned(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.json")
	if _, err := openAt(t, path); err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(readBytes(t, path), &raw); err != nil {
		t.Fatal(err)
	}
	if raw["configVersion"] != float64(ConfigSchemaVersion) {
		t.Fatalf("new config not stamped with schema %d: %v", ConfigSchemaVersion, raw["configVersion"])
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("config permissions %v err=%v", info.Mode().Perm(), err)
		}
	}
	if rep := InspectConfigFile(path); rep.State != "valid" || rep.SchemaVersion != ConfigSchemaVersion {
		t.Fatalf("fresh config report %+v", rep)
	}
}

func TestLegacyUnversionedConfigLoadsWithoutRewrite(t *testing.T) {
	dir, path := writeConfigFixture(t, `{"blockedCommands":["sudo"],"allowedDirectories":[],"defaultShell":"/bin/sh","fileReadLineLimit":10,"fileWriteLineLimit":5,"telemetryEnabled":false}`)
	before := readBytes(t, path)
	m, err := openAt(t, path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.Config()
	if len(cfg.BlockedCommands) != 1 || cfg.BlockedCommands[0] != "sudo" || cfg.FileReadLineLimit != 10 || cfg.FileWriteLineLimit != 5 || cfg.DefaultShell != "/bin/sh" {
		t.Fatalf("legacy policy values changed on load: %+v", cfg)
	}
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("loading a legacy config rewrote it")
	}
	assertNoTempFiles(t, dir)
	rep := InspectConfigFile(path)
	if rep.State != "valid" || rep.SchemaVersion != 0 || !hasFinding(rep, "legacy_unversioned", "") {
		t.Fatalf("legacy report %+v", rep)
	}
}

func TestSaveStampsSchemaAndPreservesUnknownKeys(t *testing.T) {
	_, path := writeConfigFixture(t, `{"blockedCommands":["sudo"],"allowedDirectories":[],"futureHint":{"synthetic":1},"fileReadLineLimit":10}`)
	m, err := openAt(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Set("fileWriteLineLimit", 7); err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err = json.Unmarshal(readBytes(t, path), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["configVersion"]) != "1" {
		t.Fatalf("saved config not stamped: %s", raw["configVersion"])
	}
	var hint bytes.Buffer
	if err = json.Compact(&hint, raw["futureHint"]); err != nil || hint.String() != `{"synthetic":1}` {
		t.Fatalf("unknown user key was not preserved: %s", raw["futureHint"])
	}
	if string(raw["fileWriteLineLimit"]) != "7" || !strings.Contains(string(raw["blockedCommands"]), "sudo") {
		t.Fatalf("saved values incorrect: %s", readBytes(t, path))
	}
	// T069-04: extension keys are counted, never named.
	if rep := InspectConfigFile(path); rep.State != "attention" || !hasFinding(rep, "unknown_keys", "") || hasFinding(rep, "unknown_keys", "futureHint") {
		t.Fatalf("unknown key not reported: %+v", rep)
	}
}

func TestNewerSchemaFailsClosedAndLeavesFileUntouched(t *testing.T) {
	dir, path := writeConfigFixture(t, `{"configVersion":99,"allowedDirectories":[]}`)
	before := readBytes(t, path)
	_, err := openAt(t, path)
	if err == nil || !strings.Contains(err.Error(), "schema version 99") {
		t.Fatalf("newer schema was not refused: %v", err)
	}
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("refused config was modified")
	}
	assertNoTempFiles(t, dir)
	if rep := InspectConfigFile(path); rep.State != "unsupported_version" || rep.SchemaVersion != 99 {
		t.Fatalf("newer schema report %+v", rep)
	}
}

func TestCorruptConfigFailsClosedWithActionableErrorAndNoRewrite(t *testing.T) {
	dir, path := writeConfigFixture(t, `{"blockedCommands": [`)
	before := readBytes(t, path)
	_, err := openAt(t, path)
	if err == nil {
		t.Fatal("corrupt config was accepted")
	}
	for _, want := range []string{path, "unchanged", "not reset"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("corrupt config was modified")
	}
	assertNoTempFiles(t, dir)
	if rep := InspectConfigFile(path); rep.State != "invalid" || !hasFinding(rep, "invalid_json", "") {
		t.Fatalf("corrupt report %+v", rep)
	}
}

func TestInspectReportsFindingsWithoutValues(t *testing.T) {
	_, path := writeConfigFixture(t, `{"configVersion":1,"allowedDirectories":"/synthetic/private/path","fileReadLineLimit":0,"extra":true,"blockedCommands":["a","a"],"telemetryEnabled":"yes"}`)
	rep := InspectConfigFile(path)
	if rep.State != "invalid" {
		t.Fatalf("state %q", rep.State)
	}
	for _, want := range [][2]string{{"invalid_type", "allowedDirectories"}, {"invalid_type", "telemetryEnabled"}, {"out_of_range", "fileReadLineLimit"}, {"unknown_keys", ""}, {"duplicate_entries", "blockedCommands"}} {
		if !hasFinding(rep, want[0], want[1]) {
			t.Fatalf("missing finding %v in %+v", want, rep.Findings)
		}
	}
	raw, _ := json.Marshal(rep)
	if strings.Contains(string(raw), "/synthetic/private/path") {
		t.Fatalf("report exposes configuration values: %s", raw)
	}
}

func TestInspectMissingConfigIsReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent", "config.json")
	if rep := InspectConfigFile(path); rep.State != "missing" {
		t.Fatalf("missing report %+v", rep)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("inspection created configuration state")
	}
}

func TestStaleTempFileFromInterruptedSaveIsIgnored(t *testing.T) {
	dir, path := writeConfigFixture(t, `{"configVersion":1,"blockedCommands":["sudo"],"allowedDirectories":[],"fileReadLineLimit":10}`)
	stale := filepath.Join(dir, ".dotway-config-123456")
	if err := os.WriteFile(stale, []byte(`{"blockedCommands":[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := openAt(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg := m.Config(); len(cfg.BlockedCommands) != 1 || cfg.FileReadLineLimit != 10 {
		t.Fatalf("interrupted save affected the committed config: %+v", cfg)
	}
}

func TestFailedSaveKeepsPreviousConfig(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permission fixture requires a non-root POSIX user")
	}
	dir, path := writeConfigFixture(t, `{"configVersion":1,"blockedCommands":["sudo"],"allowedDirectories":[],"fileReadLineLimit":10}`)
	m, err := openAt(t, path)
	if err != nil {
		t.Fatal(err)
	}
	before := readBytes(t, path)
	if err = os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if err = m.Set("fileReadLineLimit", 20); err == nil {
		t.Fatal("save into a read-only directory succeeded")
	}
	_ = os.Chmod(dir, 0o700)
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("failed save changed the committed config")
	}
	if got := m.Config().FileReadLineLimit; got != 10 {
		t.Fatalf("in-memory config not rolled back: %d", got)
	}
	assertNoTempFiles(t, dir)
}

func hasFinding(rep ConfigReport, code, key string) bool {
	for _, f := range rep.Findings {
		if f.Code == code && (key == "" || f.Key == key) {
			return true
		}
	}
	return false
}
