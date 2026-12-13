package release

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func mustParse(t *testing.T, value string) Version {
	t.Helper()
	v, err := Parse(value)
	if err != nil {
		t.Fatalf("Parse(%q): %v", value, err)
	}
	return v
}

func TestParseAndChannel(t *testing.T) {
	for value, channel := range map[string]string{
		"2.0.0": ChannelStable, "2.0.1": ChannelStable, "2.1.0": ChannelStable, "3.0.0": ChannelStable,
		"2.0.0-rc.1": ChannelRC, "2.0.0-rc.12": ChannelRC,
		"2.0.0-dev": ChannelDevelopment, "0.3.0-qa.20261209.6": ChannelDevelopment, "2.0.0-rc": ChannelDevelopment,
		"2.0.0-rc.x": ChannelDevelopment,
	} {
		if got := mustParse(t, value).Channel(); got != channel {
			t.Fatalf("%s channel = %s, want %s", value, got, channel)
		}
	}
	for _, bad := range []string{"", "2.0", "2.0.0.1", "02.0.0", "2.0.0-", "2.0.0-rc.01", "2.0.0+1234", "v2.0.0", "2.0.0-rc..1", "2.0.0 "} {
		if _, err := Parse(bad); err == nil {
			t.Fatalf("Parse(%q) accepted an invalid version", bad)
		}
	}
	if got := mustParse(t, "2.0.0-rc.1").Line(); got != "2.0.0" {
		t.Fatalf("line = %s", got)
	}
}

func TestCompareFollowsSemVerPrecedence(t *testing.T) {
	ordered := []string{
		"0.2.0-qa.20261208.2", "0.3.0-qa.20261209.3", "0.3.0-qa.20261209.6", "0.3.0-qa.20261212.1",
		"2.0.0-dev", "2.0.0-rc.1", "2.0.0-rc.2", "2.0.0-rc.10", "2.0.0", "2.0.1", "2.1.0", "3.0.0-rc.1", "3.0.0",
	}
	for i := range ordered {
		for j := range ordered {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := Compare(mustParse(t, ordered[i]), mustParse(t, ordered[j])); got != want {
				t.Fatalf("Compare(%s, %s) = %d, want %d", ordered[i], ordered[j], got, want)
			}
		}
	}
}

func TestReplacesNeverLetsRCReplaceStable(t *testing.T) {
	cases := []struct {
		current, incoming   string
		currentB, incomingB uint64
		want                bool
	}{
		{"0.3.0-qa.20261209.6", "2.0.0-rc.1", 0, 1490, true}, // legacy QA → RC
		{"0.3.0-qa.20261212.1", "2.0.0", 0, 1500, true},      // legacy QA → Stable
		{"2.0.0-rc.1", "2.0.0", 1490, 1500, true},            // RC → Stable
		{"2.0.0", "2.0.0-rc.1", 1500, 1490, false},           // RC never replaces Stable
		{"2.0.0", "2.0.0-rc.2", 1500, 1600, false},           // even a later-built RC
		{"2.0.0-rc.2", "2.0.0-rc.1", 1500, 1490, false},      // older RC
		{"2.0.0", "2.0.0", 1500, 1501, true},                 // rebuild with a higher build number
		{"2.0.0", "2.0.0", 1500, 1500, false},                // same build: repair, not upgrade
		{"2.0.0", "2.0.1", 1500, 1510, true},                 // patch
		{"2.0.1", "2.1.0-rc.1", 1510, 1520, true},            // next minor RC above previous Stable
	}
	for _, c := range cases {
		if got := Replaces(mustParse(t, c.current), c.currentB, mustParse(t, c.incoming), c.incomingB); got != c.want {
			t.Fatalf("Replaces(%s#%d → %s#%d) = %v, want %v", c.current, c.currentB, c.incoming, c.incomingB, got, c.want)
		}
	}
}

func writeInstall(t *testing.T, dir, version string, build uint64, desktop []byte, extra map[string]any) {
	t.Helper()
	agent := []byte("agent-binary")
	agentSum := sha256.Sum256(agent)
	desktopSum := sha256.Sum256(desktop)
	m := map[string]any{
		"schema": 2, "version": version, "revision": "1479794c25ffac2ac9f2b06b18ebef9adb7551e0",
		"files": []map[string]any{
			{"name": AgentBinaryName("windows"), "bytes": len(agent), "sha256": hex.EncodeToString(agentSum[:])},
			{"name": DesktopBinaryName("windows"), "bytes": len(desktop), "sha256": hex.EncodeToString(desktopSum[:])},
		},
	}
	if build > 0 {
		m["build_number"] = build
		m["built_at"] = "2026-12-12T00:24:35+07:00"
	}
	for k, v := range extra {
		m[k] = v
	}
	raw, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(dir, "payload.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, AgentBinaryName("windows")), agent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, DesktopBinaryName("windows")), desktop, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadInstalledVerifiesGoCoreAndDesktopBytes(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadInstalled(dir, "windows"); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("missing manifest: %v", err)
	}
	writeInstall(t, dir, "2.0.0-rc.1", 1490, []byte("desktop-binary"), nil)
	got, err := ReadInstalled(dir, "windows")
	if err != nil || got.Desktop == nil || got.Desktop.Version != "2.0.0-rc.1" || got.Desktop.Number != "1490" ||
		got.Channel != ChannelRC || got.Package.BuiltAt == "" {
		t.Fatalf("verified install = %+v / %v", got, err)
	}
	// A Desktop replaced after installation is not reported.
	if err := os.WriteFile(filepath.Join(dir, "dotway.exe"), []byte("desktop-binarY"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadInstalled(dir, "windows"); err != nil || got.Desktop != nil || got.Package.Version != "2.0.0-rc.1" {
		t.Fatalf("tampered Desktop reported: %+v / %v", got, err)
	}
	// If the GoCore bytes no longer match the package manifest, none of the
	// package or Desktop identity is trusted.
	coreChanged := t.TempDir()
	writeInstall(t, coreChanged, "2.0.0-rc.1", 1490, []byte("desktop-binary"), nil)
	if err := os.WriteFile(filepath.Join(coreChanged, AgentBinaryName("windows")), []byte("replaced-agent"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadInstalled(coreChanged, "windows"); err == nil || got.Package.Version != "" || got.Desktop != nil {
		t.Fatalf("replaced GoCore retained package identity: %+v / %v", got, err)
	}
	// Legacy QA manifests without build metadata still identify the package.
	legacy := t.TempDir()
	writeInstall(t, legacy, "0.3.0-qa.20261209.6", 0, []byte("qa"), nil)
	if got, err := ReadInstalled(legacy, "windows"); err != nil || got.Desktop == nil || got.Desktop.Number != "" || got.Channel != ChannelDevelopment {
		t.Fatalf("legacy QA install = %+v / %v", got, err)
	}
	for name, extra := range map[string]map[string]any{
		"schema":   {"schema": 1},
		"version":  {"version": "2.0.0+7"},
		"revision": {"revision": "short"},
	} {
		bad := t.TempDir()
		writeInstall(t, bad, "2.0.0", 1500, []byte("x"), extra)
		if _, err := ReadInstalled(bad, "windows"); err == nil {
			t.Fatalf("invalid %s accepted", name)
		}
	}
}

func TestDetectorRereadsOnlyOnChange(t *testing.T) {
	dir := t.TempDir()
	writeInstall(t, dir, "2.0.0-rc.1", 1490, []byte("desktop"), nil)
	d := &Detector{dir: dir, goos: "windows"}
	first, err := d.Current()
	if err != nil || first.Desktop == nil {
		t.Fatalf("first read: %+v / %v", first, err)
	}
	later := time.Now().Add(2 * time.Second)
	writeInstall(t, dir, "2.0.0", 1500, []byte("desktop-2"), nil)
	_ = os.Chtimes(filepath.Join(dir, "payload.json"), later, later)
	second, err := d.Current()
	if err != nil || second.Desktop == nil || second.Desktop.Version != "2.0.0" {
		t.Fatalf("detector did not see the upgrade: %+v / %v", second, err)
	}
	if err := os.WriteFile(filepath.Join(dir, AgentBinaryName("windows")), []byte("replaced-agent"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(filepath.Join(dir, AgentBinaryName("windows")), later.Add(2*time.Second), later.Add(2*time.Second))
	if got, err := d.Current(); err == nil || got.Package.Version != "" {
		t.Fatalf("detector cached package identity after GoCore changed: %+v / %v", got, err)
	}
	var none *Detector
	if _, err := none.Current(); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("nil detector: %v", err)
	}
}

func TestGeneratedReleaseSourceMatchesCanonicalJSON(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "release", "dotway-release.json"))
	if err != nil {
		t.Fatal(err)
	}
	var canonical struct {
		Schema     int      `json:"schema"`
		Product    string   `json:"product"`
		Components []string `json:"components"`
		Stable     string   `json:"stable"`
		RC         string   `json:"rc"`
	}
	if err := json.Unmarshal(raw, &canonical); err != nil {
		t.Fatal(err)
	}
	hasCore := false
	for _, component := range canonical.Components {
		if component == "dotway-agent" {
			hasCore = true
			break
		}
	}
	if canonical.Schema != 1 || canonical.Product != "Dotway" || !hasCore {
		t.Fatalf("canonical release source identity = %+v", canonical)
	}
	if canonical.Stable != StableVersion || canonical.RC != RCVersion {
		t.Fatalf("generated versions stable=%q rc=%q do not match canonical stable=%q rc=%q",
			StableVersion, RCVersion, canonical.Stable, canonical.RC)
	}
	if DevelopmentVersion != StableVersion+"-dev" {
		t.Fatalf("development version = %q", DevelopmentVersion)
	}
	if mustParse(t, StableVersion).Channel() != ChannelStable || mustParse(t, RCVersion).Channel() != ChannelRC {
		t.Fatalf("canonical release channels are invalid: %q / %q", StableVersion, RCVersion)
	}
}
