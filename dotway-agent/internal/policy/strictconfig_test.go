package policy

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// T069-01: one strict parse decides runtime loading, read-only inspection and
// last-known-good eligibility. Missing, null or ambiguous restriction fields
// are refused instead of being treated as an intentional empty list.

type strictCase struct {
	name, doc string
	loads     bool   // runtime and snapshot eligibility
	code, key string // expected finding when refused
}

var strictCases = []strictCase{
	{"explicit empty lists keep the unrestricted intent", `{"configVersion":1,"blockedCommands":[],"allowedDirectories":[]}`, true, "", ""},
	{"legacy explicit lists", `{"blockedCommands":["sudo"],"allowedDirectories":[]}`, true, "", ""},
	{"empty object", `{}`, false, "missing_key", "blockedCommands"},
	{"legacy missing allowedDirectories", `{"blockedCommands":["sudo"]}`, false, "missing_key", "allowedDirectories"},
	{"schema 1 missing blockedCommands", `{"configVersion":1,"allowedDirectories":["/synthetic/dir"]}`, false, "missing_key", "blockedCommands"},
	{"null blockedCommands", `{"configVersion":1,"blockedCommands":null,"allowedDirectories":[]}`, false, "null_value", "blockedCommands"},
	{"null allowedDirectories", `{"blockedCommands":["sudo"],"allowedDirectories":null}`, false, "null_value", "allowedDirectories"},
	{"null list entry", `{"blockedCommands":["sudo",null],"allowedDirectories":[]}`, false, "invalid_type", "blockedCommands"},
	{"non-string list entry", `{"blockedCommands":[],"allowedDirectories":[7]}`, false, "invalid_type", "allowedDirectories"},
	{"duplicate restriction key", `{"blockedCommands":["sudo"],"allowedDirectories":[],"blockedCommands":[]}`, false, "duplicate_key", "blockedCommands"},
	{"duplicate extension key", `{"blockedCommands":[],"allowedDirectories":[],"hint":1,"hint":2}`, false, "duplicate_key", ""},
	{"case variant beside exact key", `{"blockedCommands":["sudo"],"BlockedCommands":[],"allowedDirectories":[]}`, false, "ambiguous_key", "blockedCommands"},
	{"case variant instead of exact key", `{"blockedcommands":[],"allowedDirectories":[]}`, false, "ambiguous_key", "blockedCommands"},
	{"null schema version", `{"configVersion":null,"blockedCommands":[],"allowedDirectories":[]}`, false, "null_value", "configVersion"},
	{"fractional schema version", `{"configVersion":1.5,"blockedCommands":[],"allowedDirectories":[]}`, false, "invalid_type", "configVersion"},
	{"null telemetry", `{"blockedCommands":[],"allowedDirectories":[],"telemetryEnabled":null}`, false, "null_value", "telemetryEnabled"},
	{"null limit", `{"blockedCommands":[],"allowedDirectories":[],"fileReadLineLimit":null}`, false, "null_value", "fileReadLineLimit"},
	{"null shell", `{"blockedCommands":[],"allowedDirectories":[],"defaultShell":null}`, false, "null_value", "defaultShell"},
	{"blank-only allowedDirectories would lift the restriction", `{"configVersion":1,"blockedCommands":["sudo"],"allowedDirectories":["","  "]}`, false, "erased_restriction", "allowedDirectories"},
	{"blank-only blockedCommands would lift the restriction", `{"configVersion":1,"blockedCommands":[" "],"allowedDirectories":[]}`, false, "erased_restriction", "blockedCommands"},
	{"blank beside a real entry keeps the restriction", `{"configVersion":1,"blockedCommands":["sudo",""],"allowedDirectories":[]}`, true, "", ""},
	{"array document", `[]`, false, "invalid_json", ""},
	{"trailing document", `{"blockedCommands":[],"allowedDirectories":[]} {}`, false, "invalid_json", ""},
}

func TestStrictConfigParseDecidesRuntimeInspectionAndSnapshotAlike(t *testing.T) {
	for _, tc := range strictCases {
		t.Run(tc.name, func(t *testing.T) {
			dir, path := writeConfigFixture(t, tc.doc)
			before := readBytes(t, path)
			_, err := openAt(t, path)
			if (err == nil) != tc.loads {
				t.Fatalf("runtime load err=%v, want loads=%v", err, tc.loads)
			}
			rep := InspectConfigFile(path)
			if loads := rep.State == "valid" || rep.State == "attention"; loads != tc.loads {
				t.Fatalf("inspector state %q disagrees with runtime (loads=%v): %+v", rep.State, tc.loads, rep.Findings)
			}
			// The same bytes are eligible as a last-known-good snapshot only
			// when the runtime would load them.
			snapDir, snapPath := writeConfigFixture(t, `{"blockedCommands": [`)
			writeLastGoodForTest(t, snapPath, tc.doc)
			if _, _, info := readLastGood(snapPath); info.Valid != tc.loads {
				t.Fatalf("snapshot eligibility %v (%s), want %v", info.Valid, info.Problem, tc.loads)
			}
			_ = snapDir
			if tc.loads {
				return
			}
			if err != nil && !strings.Contains(err.Error(), "not reset") {
				t.Fatalf("refusal is not fail-closed: %v", err)
			}
			if !bytes.Equal(before, readBytes(t, path)) {
				t.Fatal("refused config was modified")
			}
			if _, statErr := os.Stat(LastGoodPath(path)); !os.IsNotExist(statErr) {
				t.Fatal("a refused config was recorded as last-known-good")
			}
			assertNoTempFiles(t, dir)
			if rep.State != "invalid" || !hasFinding(rep, tc.code, tc.key) {
				t.Fatalf("want invalid with %s %s, got %q %+v", tc.code, tc.key, rep.State, rep.Findings)
			}
		})
	}
}

func TestExplicitEmptyListsAreIntentionalAndPreserved(t *testing.T) {
	_, path := writeConfigFixture(t, `{"configVersion":1,"blockedCommands":[],"allowedDirectories":[]}`)
	m, err := openAt(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg := m.Config(); len(cfg.BlockedCommands) != 0 || len(cfg.AllowedDirectories) != 0 {
		t.Fatalf("explicit empty lists changed: %+v", cfg)
	}
	if err = m.Set("telemetryEnabled", false); err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err = json.Unmarshal(readBytes(t, path), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["blockedCommands"]) != "[]" || string(raw["allowedDirectories"]) != "[]" {
		t.Fatalf("save did not keep explicit empty lists: %s", readBytes(t, path))
	}
}

func TestLegacyIntentAndExtensionKeysSurviveMigration(t *testing.T) {
	// A Node-era file: unversioned, every policy key explicit, plus keys this
	// Agent does not own.
	_, path := writeConfigFixture(t, `{"blockedCommands":["sudo","reboot"],"defaultShell":"/bin/sh","allowedDirectories":["/synthetic/legacy"],"fileReadLineLimit":200,"fileWriteLineLimit":20,"telemetryEnabled":false,"clientId":"synthetic-client","version":"0.2.0"}`)
	rep := InspectConfigFile(path)
	if rep.State != "attention" || rep.SchemaVersion != 0 || !hasFinding(rep, "legacy_unversioned", "") || !hasFinding(rep, "unknown_keys", "") {
		t.Fatalf("legacy report %+v", rep)
	}
	cfg, extra, err := decodeConfig(readBytes(t, path))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.BlockedCommands) != 2 || len(cfg.AllowedDirectories) != 1 || cfg.FileReadLineLimit != 200 || cfg.FileWriteLineLimit != 20 || cfg.DefaultShell != "/bin/sh" {
		t.Fatalf("legacy intent changed: %+v", cfg)
	}
	encoded, err := encodeConfig(cfg, extra)
	if err != nil {
		t.Fatal(err)
	}
	again, extraAgain, err := decodeConfig(encoded)
	if err != nil || len(again.BlockedCommands) != 2 || len(extraAgain) != 2 || !strings.Contains(string(encoded), `"configVersion": 1`) {
		t.Fatalf("round trip lost intent: err=%v %s", err, encoded)
	}
}

func TestInspectorNeverEchoesExtensionKeyNames(t *testing.T) {
	_, path := writeConfigFixture(t, `{"configVersion":1,"blockedCommands":[],"allowedDirectories":[],"private-project-alice":true,"hint":{}}`)
	rep := InspectConfigFile(path)
	raw, _ := json.Marshal(rep)
	if strings.Contains(string(raw), "private-project-alice") || strings.Contains(string(raw), `"hint"`) {
		t.Fatalf("report echoes extension key names: %s", raw)
	}
	if !hasFinding(rep, "unknown_keys", "") || !strings.Contains(findingDetail(rep, "unknown_keys"), "2 ") {
		t.Fatalf("extension keys not counted: %+v", rep.Findings)
	}
}

// T069-07: inspection describes the effective value the runtime applies.
func TestLimitFindingsDescribeEffectiveValues(t *testing.T) {
	_, path := writeConfigFixture(t, `{"configVersion":1,"blockedCommands":[],"allowedDirectories":[],"fileReadLineLimit":0,"fileWriteLineLimit":200000}`)
	rep := InspectConfigFile(path)
	read, write := findingDetailFor(rep, "out_of_range", "fileReadLineLimit"), findingDetailFor(rep, "out_of_range", "fileWriteLineLimit")
	if !strings.Contains(read, "default 1000") || strings.Contains(read, "clamped") {
		t.Fatalf("nonpositive read limit wording: %q", read)
	}
	if !strings.Contains(write, "clamped to 100000") {
		t.Fatalf("high write limit wording: %q", write)
	}
	cfg, _, err := decodeConfig(readBytes(t, path))
	if err != nil || cfg.FileReadLineLimit != 1000 || cfg.FileWriteLineLimit != 100000 {
		t.Fatalf("effective limits %+v err=%v", cfg, err)
	}
}

func findingDetail(rep ConfigReport, code string) string { return findingDetailFor(rep, code, "") }

func findingDetailFor(rep ConfigReport, code, key string) string {
	for _, f := range rep.Findings {
		if f.Code == code && (key == "" || f.Key == key) {
			return f.Detail
		}
	}
	return ""
}
