package policy

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Residual T069 findings from the final independent review of 7e687d8
// (independent branch commit 781e762). Synthetic local fixtures only.

// T069-01: a restriction list whose entries are all blank must not lift the
// restriction through the policy-change path either; [] stays the opt-out.
func TestSetRefusesListsThatEraseRestrictions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	m, err := Open(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err = m.Set("allowedDirectories", []string{t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if err = m.Set("blockedCommands", []any{"sudo"}); err != nil {
		t.Fatal(err)
	}
	before := readBytes(t, path)
	for _, key := range []string{"allowedDirectories", "blockedCommands"} {
		for _, value := range []any{[]string{"", "  "}, []any{" "}} {
			if err := m.Set(key, value); err == nil {
				t.Fatalf("%s=%v lifted the restriction", key, value)
			}
		}
	}
	if !bytes.Equal(readBytes(t, path), before) {
		t.Fatal("a refused change rewrote the configuration")
	}
	if cfg := m.Config(); len(cfg.AllowedDirectories) != 1 || len(cfg.BlockedCommands) != 1 {
		t.Fatalf("in-memory policy changed: %+v", cfg)
	}
	if err = m.Set("blockedCommands", []any{}); err != nil {
		t.Fatalf("[] is the explicit opt-out: %v", err)
	}
}

// T069-01: an encoded save never exceeds the reader's budget, so a save can
// never produce a file the Agent refuses on its next start.
func TestSaveRefusesConfigAboveTheReadBudget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	m, err := Open(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	before := readBytes(t, path)
	var huge []string
	for size := 0; size <= configMaxBytes; size += 40 {
		huge = append(huge, fmt.Sprintf("synthetic-blocked-command-%08d", len(huge)))
	}
	err = m.Set("blockedCommands", huge)
	if err == nil || !strings.Contains(err.Error(), "nothing was saved") {
		t.Fatalf("an oversized policy was accepted: %v", err)
	}
	if !bytes.Equal(readBytes(t, path), before) {
		t.Fatal("an oversized save replaced the configuration")
	}
	if len(m.Config().BlockedCommands) == len(huge) {
		t.Fatal("the refused policy stayed in effect in memory")
	}
	if _, err = openAt(t, path); err != nil {
		t.Fatalf("configuration no longer loads: %v", err)
	}
}

func failWith(msg string) func() error { return func() error { return errors.New(msg) } }

// T069-02: the snapshot is marked superseded before the primary advances; if
// that marker cannot be written, the save is refused and nothing changes.
// Both persistence paths are exercised, alone and together.
func TestSaveOrderingWithFailedPersistencePaths(t *testing.T) {
	cases := []struct {
		name               string
		snapshotFails      bool
		staleFails         bool
		saved, staleRecord bool
	}{
		{"snapshot write fails", true, false, true, true},
		{"staleness record fails", false, true, false, false},
		{"both fail", true, true, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.json")
			audit := filepath.Join(dir, "audit.jsonl")
			m, err := Open(path, audit) // snapshot: the unrestricted defaults
			if err != nil {
				t.Fatal(err)
			}
			before, snapshot := readBytes(t, path), readLastGoodFixture(t, path).SHA256
			if tc.snapshotFails {
				lastGoodWriteFault = failWith("synthetic snapshot failure")
			}
			if tc.staleFails {
				staleRecordWriteFault = failWith("synthetic staleness failure")
			}
			err = m.Set("allowedDirectories", []string{t.TempDir()})
			lastGoodWriteFault, staleRecordWriteFault = nil, nil
			m.Close()
			if (err == nil) != tc.saved {
				t.Fatalf("saved=%v err=%v", err == nil, err)
			}
			if !tc.saved {
				if !bytes.Equal(readBytes(t, path), before) || readLastGoodFixture(t, path).SHA256 != snapshot {
					t.Fatal("a refused save changed the configuration or its snapshot")
				}
				if !strings.Contains(string(readBytes(t, audit)), "recovery_state_unavailable") {
					t.Fatal("the refusal was not audited")
				}
			}
			_, statErr := os.Stat(lastGoodStalePath(path))
			if (statErr == nil) != tc.staleRecord {
				t.Fatalf("stale record present=%v, want %v", statErr == nil, tc.staleRecord)
			}
			// Whatever happened, a damaged file is never restored to an older
			// policy than the one last committed.
			committed := readBytes(t, path)
			if err := os.WriteFile(path, []byte(`{"allowedDirectories": [`), 0o600); err != nil {
				t.Fatal(err)
			}
			plan := PlanConfigRecovery(path)
			if plan.Action == "restore_last_good" && plan.LastGood.SHA256 != sha(committed) {
				t.Fatalf("an older snapshot was offered: %+v", plan)
			}
		})
	}
}

// T069-02: a save killed between its steps never leaves an older snapshot
// that looks current, so recovery cannot undo a committed change.
func TestSaveHardTerminationNeverLeavesAnUnmarkedOlderSnapshot(t *testing.T) {
	for _, stage := range []string{"after-invalidate", "after-commit"} {
		t.Run(stage, func(t *testing.T) {
			_, path := restrictiveFixture(t)
			original := readBytes(t, path)
			helper := startPolicyHelper(t, "save", "BLOCKED "+stage, "DOTWAY_HELPER_CONFIG="+path, "DOTWAY_HELPER_BLOCK="+stage)
			helper.stop() // SIGKILL on POSIX, TerminateProcess on Windows
			committed := readBytes(t, path)
			if advanced := !bytes.Equal(committed, original); advanced != (stage == "after-commit") {
				t.Fatalf("primary advanced=%v at %s", advanced, stage)
			}
			if err := os.WriteFile(path, []byte(`{"allowedDirectories": [`), 0o600); err != nil {
				t.Fatal(err)
			}
			plan := PlanConfigRecovery(path)
			if plan.Action == "restore_last_good" {
				t.Fatalf("recovery offered a snapshot after a save was interrupted at %s: %+v", stage, plan)
			}
			if plan.ReasonCode != "last_good_stale" {
				t.Fatalf("interrupted save not visible as staleness: %+v", plan)
			}
			// A fixed, valid file self-heals on the next successful load.
			if err := os.WriteFile(path, committed, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openAt(t, path); err != nil {
				t.Fatal(err)
			}
			if info := PlanConfigRecovery(path).LastGood; info.Stale || info.SHA256 != sha(committed) {
				t.Fatalf("snapshot did not catch up after a clean load: %+v", info)
			}
		})
	}
}

// T069-03: tool names and reasons come from closed sets; identifier-shaped
// private values become "other", and dotted registered names survive.
func TestExportUsesClosedToolAndReasonSets(t *testing.T) {
	e := NewActivityExporter("read_file", "browser.snapshot")
	export := func(details map[string]any) map[string]any {
		return e.Export(ActivityRecord{At: time.Now(), Event: "tool.call", Outcome: "success", Details: details}).Fields
	}
	for _, name := range []string{"read_file", "browser.snapshot"} {
		if got := export(map[string]any{"tool": name})["tool"]; got != name {
			t.Fatalf("registered tool %q exported as %v", name, got)
		}
	}
	for _, private := range []string{"synth_customer_acme_identifier", "SYNTH Free Text", "browser.unregistered"} {
		if got := export(map[string]any{"tool": private})["tool"]; got != "other" {
			t.Fatalf("unregistered tool %q exported as %v", private, got)
		}
		if got := export(map[string]any{"reason": private})["reason"]; got != "other" {
			t.Fatalf("unknown reason %q exported as %v", private, got)
		}
	}
	if got := export(map[string]any{"reason": "outside_allowed_directories"})["reason"]; got != "outside_allowed_directories" {
		t.Fatalf("known reason exported as %v", got)
	}
	if got := export(map[string]any{"reason": "invalid path"})["reason"]; got != "invalid_path" {
		t.Fatalf("legacy reason exported as %v", got)
	}
}

// T069-03: every reason code this Agent writes is in the closed export set.
func TestExportReasonsCoverWrittenCodes(t *testing.T) {
	written := map[string]string{}
	literal := regexp.MustCompile(`"reason":\s*"([a-z_]+)"`)
	err := filepath.WalkDir(filepath.Join("..", ".."), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range literal.FindAllStringSubmatch(string(raw), -1) {
			written[m[1]] = path
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("configrecovery.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, re := range []*regexp.Regexp{regexp.MustCompile(`block\("([a-z_]+)"`), regexp.MustCompile(`(?:finish|abandon)\("[a-z]+",\s*"([a-z_]+)"`), regexp.MustCompile(`code\s*:?=\s*"([a-z_]+)"`)} {
		for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
			written[m[1]] = "configrecovery.go"
		}
	}
	for _, err := range []error{errOutsideAllowedDirectories, errAllowedDirectoryChanged, errors.New("synthetic")} {
		written[pathDenialReason(err)] = "paths.go"
	}
	if len(written) < 20 {
		t.Fatalf("reason scan found too few codes (%d); the scan is broken", len(written))
	}
	for code, where := range written {
		if !exportReasons[code] {
			t.Errorf("reason %q written in %s is missing from the export set", code, where)
		}
	}
}
