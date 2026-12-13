package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"dotway.dev/agent/internal/buildinfo"
	platformservice "dotway.dev/agent/internal/service"
)

// T062: DOTWAY terminal branding is human-only; machine output stays clean.

func TestBannerIsPlainASCII(t *testing.T) {
	lines := bannerLines()
	if len(lines) != 5 {
		t.Fatalf("banner has %d lines", len(lines))
	}
	for _, line := range lines {
		if line != strings.TrimRight(line, " ") || len(line) > 64 {
			t.Fatalf("banner line not trimmed/bounded: %q", line)
		}
		for _, r := range line {
			if r < 0x20 || r > 0x7e {
				t.Fatalf("banner contains non-printable or non-ASCII rune %q", r)
			}
		}
	}
}

func TestHelpBannerOnlyForInteractiveTerminals(t *testing.T) {
	var plain, tty bytes.Buffer
	usage(&plain, false)
	usage(&tty, true)
	if strings.Contains(plain.String(), bannerLines()[1]) {
		t.Fatal("non-interactive help contains the banner")
	}
	if !strings.HasPrefix(plain.String(), "Dotway Agent "+buildinfo.Version+"\n") {
		t.Fatalf("plain help header: %q", strings.SplitN(plain.String(), "\n", 2)[0])
	}
	if !strings.HasPrefix(tty.String(), strings.Join(bannerLines(), "\n")+"\n") {
		t.Fatal("interactive help does not start with the DOTWAY banner")
	}
	if !strings.HasSuffix(tty.String(), plain.String()) {
		t.Fatal("interactive help changed the plain help body")
	}
	if !strings.Contains(plain.String(), "dotway-agent diagnostics [--json]") {
		t.Fatal("help does not document diagnostics")
	}
}

func TestInteractiveOutputDetection(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if interactiveOutput(f) {
		t.Fatal("regular file treated as interactive")
	}
	if runtime.GOOS == "windows" {
		return
	}
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	t.Setenv("DOTWAY_NO_BANNER", "1")
	if interactiveOutput(null) {
		t.Fatal("DOTWAY_NO_BANNER did not disable the banner")
	}
	t.Setenv("DOTWAY_NO_BANNER", "")
	t.Setenv("TERM", "dumb")
	if interactiveOutput(null) {
		t.Fatal("TERM=dumb did not disable the banner")
	}
}

func TestRemoteConfigUsesBuildIdentity(t *testing.T) {
	cfg := remoteConfig(commonOptions{server: "https://gateway.example.invalid"}, t.TempDir())
	if cfg.AgentVersion != buildinfo.Version || cfg.RuntimeVersion != "dotway-go-"+buildinfo.Version {
		t.Fatalf("remote identity %q/%q", cfg.AgentVersion, cfg.RuntimeVersion)
	}
}

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	runErr := fn()
	os.Stdout = saved
	_ = w.Close()
	raw, _ := io.ReadAll(r)
	return string(raw), runErr
}

func stubService(t *testing.T, value platformservice.Status, err error) {
	t.Helper()
	saved := currentServiceStatus
	currentServiceStatus = func() (platformservice.Status, error) { return value, err }
	t.Cleanup(func() { currentServiceStatus = saved })
}

// Desktop agentctl unmarshals the entire status stdout.
func TestStatusStdoutIsPureJSON(t *testing.T) {
	stubService(t, platformservice.Status{}, errors.New("synthetic: no service manager"))
	t.Setenv("DOTWAY_NO_BANNER", "")
	out, err := captureStdout(t, func() error { return status([]string{"--state-dir", t.TempDir()}) })
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err = json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("status stdout is not pure JSON: %v\n%s", err, out)
	}
	if parsed["product"] != "Dotway" || parsed["enrolled"] != false {
		t.Fatalf("status shape changed: %v", parsed)
	}
}

// T064: sanitized, read-only local diagnostics.

type diagFixture struct {
	home, state, config, audit string
}

func newDiagFixture(t *testing.T, configBody string, enrolled bool) diagFixture {
	t.Helper()
	home := t.TempDir()
	f := diagFixture{
		home:   home,
		state:  filepath.Join(home, "state", "dotway"),
		config: filepath.Join(home, "config", "dotway", "config.json"),
		audit:  filepath.Join(home, "config", "dotway", "audit.jsonl"),
	}
	write := func(path, body string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if enrolled {
		write(filepath.Join(f.state, "pairing.json"), `{"server":"https://user:SYNTH_GATEWAY_PW@gateway.example.invalid/path","device_id":"pc5ynth0123456789abc","request_id":"SYNTH_REQUEST_ID","auth_context":"SYNTH_AUTH_CONTEXT","owner_binding":"SYNTH_OWNER_BINDING","enrollment_binding":"SYNTH_ENROLL_BINDING"}`)
		write(filepath.Join(f.state, "identity.pem"), "SYNTH_PRIVATE_KEY_MATERIAL")
		write(filepath.Join(f.state, "lifecycle.json"), `{"schema":1,"state":"ready","updated_at":"2026-12-03T00:00:00Z","details":{"error":"token=SYNTH_LIFECYCLE_TOKEN"}}`)
	}
	if configBody != "" {
		write(f.config, configBody)
	}
	write(f.audit, `{"event":"tool.call","details":{"tool":"SYNTH_AUDIT_CONTENT"}}`+"\n")
	return f
}

func (f diagFixture) input(svc platformservice.Status, svcErr error) diagnosticsInput {
	return diagnosticsInput{
		stateDir: f.state, configPath: f.config, auditPath: f.audit, home: f.home,
		service: func() (platformservice.Status, error) { return svc, svcErr },
	}
}

func treeSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			out[path] = "dir"
			return nil
		}
		raw, _ := os.ReadFile(path)
		out[path] = string(raw)
		return nil
	})
	return out
}

func TestDiagnosticsReportIsSanitizedAndReadOnly(t *testing.T) {
	f := newDiagFixture(t, `{"configVersion":1,"allowedDirectories":["/synthetic/private/dir"],"blockedCommands":["sudo"]}`, true)
	before := treeSnapshot(t, f.home)
	rep := collectDiagnostics(f.input(platformservice.Status{Installed: true, Running: false, Manager: "synthetic"}, nil))
	var text bytes.Buffer
	renderDiagnosticsText(&text, rep)
	raw, _ := json.Marshal(rep)
	for _, out := range []string{string(raw), text.String()} {
		for _, forbidden := range []string{
			"SYNTH_REQUEST_ID", "SYNTH_AUTH_CONTEXT", "SYNTH_OWNER_BINDING", "SYNTH_ENROLL_BINDING",
			"SYNTH_PRIVATE_KEY_MATERIAL", "SYNTH_LIFECYCLE_TOKEN", "SYNTH_GATEWAY_PW", "SYNTH_AUDIT_CONTENT",
			"/synthetic/private/dir", "pc5ynth0123456789abc", f.home,
		} {
			if strings.Contains(out, forbidden) {
				t.Fatalf("diagnostics exposed %q:\n%s", forbidden, out)
			}
		}
	}
	if !rep.Enrolled || rep.DeviceID != "pc5y...9abc" || rep.Gateway != "https://gateway.example.invalid" || rep.Lifecycle != "ready" {
		t.Fatalf("enrollment summary: %+v", rep)
	}
	if rep.Config.State != "valid" || rep.Config.AllowedDirectories != 1 || rep.Config.BlockedCommands != 1 {
		t.Fatalf("config summary: %+v", rep.Config)
	}
	if !rep.Audit.Present || rep.Audit.Bytes == 0 || rep.Audit.RetainedFiles != 4 || !rep.Audit.MetadataOnly {
		t.Fatalf("audit summary: %+v", rep.Audit)
	}
	if rep.StateDir != roleStateDir || !rep.IdentityPresent {
		t.Fatalf("state summary: %q identity=%v", rep.StateDir, rep.IdentityPresent)
	}
	if rep.Service == nil || !rep.Service.Installed || !containsText(rep.Attention, "not running") {
		t.Fatalf("service attention: %+v %v", rep.Service, rep.Attention)
	}
	after := treeSnapshot(t, f.home)
	if len(before) != len(after) {
		t.Fatalf("diagnostics changed the state tree: %d -> %d entries", len(before), len(after))
	}
	for path, content := range before {
		if after[path] != content {
			t.Fatalf("diagnostics modified %s", path)
		}
	}
}

func TestDiagnosticsAttentionIsActionable(t *testing.T) {
	f := newDiagFixture(t, `{"blockedCommands": [`, false)
	rep := collectDiagnostics(f.input(platformservice.Status{}, errors.New("synthetic unavailable")))
	if rep.Config.State != "invalid" || rep.Enrolled || rep.Service != nil {
		t.Fatalf("report %+v", rep)
	}
	// Q5/T069-04: point to the local check instead of advising to move the
	// file, which could lead to fresh defaults.
	if !containsText(rep.Attention, "dotway-agent config check") || containsText(rep.Attention, "move") || !containsText(rep.Attention, "dotway-agent enroll") {
		t.Fatalf("attention not actionable: %v", rep.Attention)
	}
	missing := newDiagFixture(t, "", false)
	if rep = collectDiagnostics(missing.input(platformservice.Status{}, nil)); rep.Config.State != "missing" {
		t.Fatalf("missing config state %q", rep.Config.State)
	}
	if _, err := os.Stat(missing.config); !os.IsNotExist(err) {
		t.Fatal("diagnostics created a configuration file")
	}
}

func TestDiagnosticsJSONIsCleanMachineOutput(t *testing.T) {
	f := newDiagFixture(t, `{"configVersion":1}`, false)
	var out bytes.Buffer
	if err := writeDiagnostics(&out, true, f.input(platformservice.Status{}, nil)); err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("diagnostics --json is not pure JSON: %v\n%s", err, out.String())
	}
	if parsed["version"] != buildinfo.Version || parsed["component"] != "dotway-agent" {
		t.Fatalf("identity: %v", parsed)
	}
	var text bytes.Buffer
	if err := writeDiagnostics(&text, false, f.input(platformservice.Status{}, nil)); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text.String(), "Dotway diagnostics\n") || strings.Contains(text.String(), bannerLines()[1]) {
		t.Fatalf("human diagnostics format: %q", text.String())
	}
}

func containsText(items []string, want string) bool {
	for _, item := range items {
		if strings.Contains(item, want) {
			return true
		}
	}
	return false
}

func TestVersionFlagPrintsOnlyReleaseIdentity(t *testing.T) {
	savedVersion := buildinfo.Version
	savedNumber, savedRevision, savedBuiltAt := buildinfo.BuildNumber, buildinfo.Revision, buildinfo.BuiltAt
	t.Cleanup(func() {
		buildinfo.Version = savedVersion
		buildinfo.BuildNumber, buildinfo.Revision, buildinfo.BuiltAt = savedNumber, savedRevision, savedBuiltAt
	})
	buildinfo.Version = "2.0.0-rc.1"
	buildinfo.BuildNumber = "1490"
	buildinfo.Revision = strings.Repeat("a", 40)
	buildinfo.BuiltAt = "2026-12-12T00:24:35Z"

	out, err := captureStdout(t, func() error { return serve([]string{"--version"}) })
	if err != nil {
		t.Fatal(err)
	}
	if out != "dotway-agent 2.0.0-rc.1\n" {
		t.Fatalf("--version = %q", out)
	}
	if strings.Contains(out, "1490") || strings.Contains(out, "2026-12-12") {
		t.Fatalf("--version leaked build metadata: %q", out)
	}
}

func TestDiagnosticsSeparatesReleaseAndBuildMetadata(t *testing.T) {
	savedVersion := buildinfo.Version
	savedNumber, savedRevision, savedBuiltAt := buildinfo.BuildNumber, buildinfo.Revision, buildinfo.BuiltAt
	t.Cleanup(func() {
		buildinfo.Version = savedVersion
		buildinfo.BuildNumber, buildinfo.Revision, buildinfo.BuiltAt = savedNumber, savedRevision, savedBuiltAt
	})
	buildinfo.Version = "2.0.0-rc.1"
	buildinfo.BuildNumber = "1490"
	buildinfo.Revision = strings.Repeat("b", 40)
	buildinfo.BuiltAt = "2026-12-12T00:24:35Z"

	f := newDiagFixture(t, `{"configVersion":1}`, false)
	rep := collectDiagnostics(f.input(platformservice.Status{}, nil))
	if rep.Version != "2.0.0-rc.1" || rep.Channel != "rc" || rep.Build == nil {
		t.Fatalf("release diagnostics = %+v", rep)
	}
	if rep.Build.Version != "" || rep.Build.Number != "1490" || rep.Build.Revision != strings.Repeat("b", 40) ||
		rep.Build.BuiltAt != "2026-12-12T00:24:35Z" {
		t.Fatalf("build diagnostics = %+v", rep.Build)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"build":{"version"`) {
		t.Fatalf("build metadata duplicated the release version: %s", raw)
	}
	var text bytes.Buffer
	renderDiagnosticsText(&text, rep)
	if !strings.Contains(text.String(), "Agent:       dotway-agent 2.0.0-rc.1") ||
		!strings.Contains(text.String(), "Release:     rc channel") ||
		!strings.Contains(text.String(), "Build:       build 1490 · bbbbbbbbbbbb · 2026-12-12T00:24:35Z") {
		t.Fatalf("diagnostics text = %q", text.String())
	}
}
