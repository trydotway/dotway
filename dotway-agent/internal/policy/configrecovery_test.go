package policy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// T067: explicit, fail-closed configuration recovery with synthetic files.

var recoveryNow = time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)

func readLastGoodFixture(t *testing.T, configPath string) lastGoodEnvelope {
	t.Helper()
	var env lastGoodEnvelope
	if err := json.Unmarshal(readBytes(t, LastGoodPath(configPath)), &env); err != nil {
		t.Fatal(err)
	}
	return env
}

func sha(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func assertNoRecoveryTemps(t *testing.T, dir string) {
	t.Helper()
	for _, pattern := range []string{".dotway-config-*", ".dotway-last-good-*"} {
		if matches, _ := filepath.Glob(filepath.Join(dir, pattern)); len(matches) != 0 {
			t.Fatalf("temporary files left behind: %v", matches)
		}
	}
}

// restrictiveFixture creates a committed config with one allowed directory,
// which also produces its last-known-good snapshot through the normal save path.
func restrictiveFixture(t *testing.T) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, "config.json")
	m, err := Open(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Set("allowedDirectories", []string{t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	m.Close()
	return dir, path
}

func TestSavesAndLoadsMaintainVerifiedLastGoodSnapshot(t *testing.T) {
	dir, path := restrictiveFixture(t)
	env := readLastGoodFixture(t, path)
	if env.Type != lastGoodType || env.Schema != 1 || env.SHA256 != sha(readBytes(t, path)) || env.Config != string(readBytes(t, path)) {
		t.Fatalf("last-good does not mirror the committed config: %+v", env)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(LastGoodPath(path)); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("last-good permissions: %v %v", info.Mode().Perm(), err)
		}
	}
	assertNoRecoveryTemps(t, dir)

	_, legacy := writeConfigFixture(t, `{"blockedCommands":["sudo"],"allowedDirectories":[]}`)
	before := readBytes(t, legacy)
	if _, err := openAt(t, legacy); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, readBytes(t, legacy)) {
		t.Fatal("creating a last-good snapshot rewrote the config")
	}
	if got := readLastGoodFixture(t, legacy); got.SHA256 != sha(before) {
		t.Fatal("valid load did not snapshot the effective config")
	}
}

func TestMissingConfigWithLastGoodFailsClosed(t *testing.T) {
	_, path := restrictiveFixture(t)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	_, err := openAt(t, path)
	if err == nil || !strings.Contains(err.Error(), "last-known-good") || !strings.Contains(err.Error(), "not reset") {
		t.Fatalf("missing config with a last-good copy did not fail closed: %v", err)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("defaults were written over a lost restrictive policy")
	}
}

func TestMissingConfigWithoutLastGoodStillCreatesDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	m, err := openAt(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(m.Config().BlockedCommands); got != len(defaultBlockedCommands) {
		t.Fatalf("fresh install defaults changed: %d blocked commands", got)
	}
	if _, err = os.Stat(LastGoodPath(path)); err != nil {
		t.Fatal("fresh install did not create a last-good snapshot")
	}
}

func TestRecoveryRefusesWhenConfigLoads(t *testing.T) {
	dir, path := restrictiveFixture(t)
	// A more permissive last-good must never replace a loading config.
	permissive := `{"configVersion":1,"blockedCommands":[],"allowedDirectories":[]}`
	writeLastGoodForTest(t, path, permissive)
	before := readBytes(t, path)
	plan := PlanConfigRecovery(path)
	if plan.Action != "none" {
		t.Fatalf("plan for a loading config: %+v", plan)
	}
	if _, err := applyReviewed(t, path); err == nil {
		t.Fatal("recovery replaced a configuration that still loads")
	}
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("refused recovery changed the config")
	}
	assertNoRecoveryTemps(t, dir)
}

func TestRecoveryRefusesNewerSchemaAndUnverifiedSnapshots(t *testing.T) {
	cases := []struct {
		name, config, lastGood, want string
		tamper                       bool
	}{
		{"newer config schema", `{"configVersion":99}`, `{"configVersion":1,"blockedCommands":["sudo"]}`, "newer", false},
		{"no last-good", `{"blockedCommands": [`, "", "no last-known-good", false},
		{"tampered last-good", `{"blockedCommands": [`, `{"configVersion":1,"blockedCommands":["sudo"]}`, "checksum", true},
		{"newer last-good", `{"blockedCommands": [`, `{"configVersion":42}`, "last-known-good", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, path := writeConfigFixture(t, tc.config)
			if tc.lastGood != "" {
				writeLastGoodForTest(t, path, tc.lastGood)
			}
			if tc.tamper {
				env := readLastGoodFixture(t, path)
				env.Config = strings.Replace(env.Config, "sudo", "", 1)
				raw, _ := json.Marshal(env)
				if err := os.WriteFile(LastGoodPath(path), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := readBytes(t, path)
			plan := PlanConfigRecovery(path)
			if plan.Action != "blocked" || !strings.Contains(plan.Reason+" "+plan.LastGood.Problem, tc.want) {
				t.Fatalf("plan %+v, want blocked mentioning %q", plan, tc.want)
			}
			if _, err := applyReviewed(t, path); err == nil {
				t.Fatal("blocked recovery was applied")
			}
			if !bytes.Equal(before, readBytes(t, path)) {
				t.Fatal("blocked recovery changed the config")
			}
			assertNoRecoveryTemps(t, dir)
		})
	}
}

func TestApplyRecoveryRestoresLastGoodAndQuarantinesCorruptFile(t *testing.T) {
	dir, path := restrictiveFixture(t)
	good := readLastGoodFixture(t, path)
	corrupt := []byte(`{"allowedDirectories": [`)
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	taken := path + ".invalid-20261203T000000Z"
	if err := os.WriteFile(taken, []byte("older quarantine"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan := PlanConfigRecovery(path)
	if plan.Action != "restore_last_good" || plan.ConfigState != "invalid" || !plan.LastGood.Valid {
		t.Fatalf("plan %+v", plan)
	}
	before := treeSnapshotPolicy(t, dir)
	if again := treeSnapshotPolicy(t, dir); len(before) != len(again) {
		t.Fatal("planning changed the directory")
	}
	result, err := applyReviewed(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Restored || result.SHA256 != good.SHA256 || string(readBytes(t, path)) != good.Config {
		t.Fatalf("restore result %+v", result)
	}
	if result.QuarantinedAs != filepath.Base(taken)+"-1" || !bytes.Equal(readBytes(t, filepath.Join(dir, result.QuarantinedAs)), corrupt) {
		t.Fatalf("corrupt file not preserved: %+v", result)
	}
	if string(readBytes(t, taken)) != "older quarantine" {
		t.Fatal("an existing quarantine file was overwritten")
	}
	m, err := openAt(t, path)
	if err != nil || len(m.Config().AllowedDirectories) != 1 {
		t.Fatalf("restored policy does not load as before: %v", err)
	}
	assertNoRecoveryTemps(t, dir)
}

func TestApplyRecoveryRestoresMissingConfig(t *testing.T) {
	dir, path := restrictiveFixture(t)
	good := readLastGoodFixture(t, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	result, err := applyReviewed(t, path)
	if err != nil || result.QuarantinedAs != "" || string(readBytes(t, path)) != good.Config {
		t.Fatalf("missing-config recovery %+v err=%v", result, err)
	}
	assertNoRecoveryTemps(t, dir)
}

func TestApplyRecoveryInterruptionRollsBack(t *testing.T) {
	for _, stage := range []string{"after-quarantine", "before-commit"} {
		t.Run(stage, func(t *testing.T) {
			dir, path := restrictiveFixture(t)
			corrupt := []byte(`{"blockedCommands": [`)
			if err := os.WriteFile(path, corrupt, 0o600); err != nil {
				t.Fatal(err)
			}
			recoveryFault = func(s string) error {
				if s == stage {
					return errors.New("synthetic interruption")
				}
				return nil
			}
			defer func() { recoveryFault = nil }()
			if _, err := applyReviewed(t, path); err == nil {
				t.Fatal("interrupted recovery reported success")
			}
			if !bytes.Equal(readBytes(t, path), corrupt) {
				t.Fatal("interrupted recovery did not roll back to the original file")
			}
			if matches, _ := filepath.Glob(path + ".invalid-*"); len(matches) != 0 {
				t.Fatalf("rollback left a quarantine file: %v", matches)
			}
			assertNoRecoveryTemps(t, dir)
		})
	}
}

func TestRecoveryPlanDisclosesAccessExpansion(t *testing.T) {
	_, path := writeConfigFixture(t, `{"blockedCommands": [`)
	writeLastGoodForTest(t, path, `{"configVersion":1,"blockedCommands":["sudo"],"allowedDirectories":[]}`)
	plan := PlanConfigRecovery(path)
	notes := strings.Join(plan.AccessNotes, " | ")
	if plan.Action != "restore_last_good" || !strings.Contains(notes, "unrestricted file access") || !strings.Contains(notes, "fewer than the") {
		t.Fatalf("access expansion not disclosed: %+v", plan)
	}
	raw, _ := json.Marshal(plan)
	if strings.Contains(string(raw), `"sudo"`) {
		t.Fatal("plan exposes configured values")
	}
}

// writeLastGoodForTest writes a valid snapshot envelope for synthetic text.
func writeLastGoodForTest(t *testing.T, configPath, text string) {
	t.Helper()
	if err := writeLastGood(configPath, []byte(text), recoveryNow); err != nil {
		t.Fatal(err)
	}
}

func treeSnapshotPolicy(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		out[e.Name()] = string(raw)
	}
	return out
}
