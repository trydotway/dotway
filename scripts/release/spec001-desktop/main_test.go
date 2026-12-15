package main

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAgentReleaseLDFlags(t *testing.T) {
	identity := releaseIdentity{
		Version: "2.0.0-rc.1", BuildNumber: 604, Revision: strings.Repeat("a", 40),
		Channel: "rc", BuiltAt: "2026-12-12T03:30:00Z",
	}
	got := agentReleaseLDFlags(identity)
	for _, want := range []string{
		"dotway.dev/agent/internal/buildinfo.Version=2.0.0-rc.1",
		"dotway.dev/agent/internal/buildinfo.BuildNumber=604",
		"dotway.dev/agent/internal/buildinfo.Revision=" + strings.Repeat("a", 40),
		"dotway.dev/agent/internal/buildinfo.BuiltAt=2026-12-12T03:30:00Z",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("agentReleaseLDFlags() = %q, missing %q", got, want)
		}
	}
}

func TestEngineeringVersionAndTargets(t *testing.T) {
	for _, valid := range []string{"0.2.0", "0.2.0-dev", "0.2.0-qa.20261203.1"} {
		if !validVersion(valid) {
			t.Errorf("rejected %q", valid)
		}
	}
	for _, invalid := range []string{"", "1.01.0", "1.0.0-01", "1.2", "1.2.3-rc..1", "1.2.3+build", "1.2.3-\nvalue"} {
		if validVersion(invalid) {
			t.Errorf("accepted %q", invalid)
		}
	}
	for _, invalid := range []string{"", "windows-arm64", "linux-amd64,linux-amd64", "darwin-arm64, Linux-amd64"} {
		if _, err := parseTargets(invalid); err == nil {
			t.Errorf("accepted target %q", invalid)
		}
	}
	if targets, err := parseTargets("windows-amd64,linux-arm64"); err != nil || strings.Join(targets, ",") != "linux-arm64,windows-amd64" {
		t.Fatalf("targets %v, %v", targets, err)
	}
}

func TestLinuxSandboxPackaging(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "DEBIAN"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeLinuxSandboxPackaging(root); err != nil {
		t.Fatal(err)
	}
	checks := []struct {
		path string
		mode os.FileMode
		want []string
	}{
		{filepath.Join(root, "etc", "apparmor.d", "dotway-desktop"), 0o644, []string{"/usr/lib/dotway/dotway flags=(unconfined)", "userns,"}},
		{filepath.Join(root, "DEBIAN", "postinst"), 0o755, []string{"apparmor_parser -r /etc/apparmor.d/dotway-desktop"}},
		{filepath.Join(root, "DEBIAN", "prerm"), 0o755, []string{"remove|deconfigure", "apparmor_parser -R /etc/apparmor.d/dotway-desktop"}},
	}
	for _, check := range checks {
		raw, err := os.ReadFile(check.path)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(check.path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != check.mode {
			t.Fatalf("%s mode = %o, want %o", check.path, got, check.mode)
		}
		for _, want := range check.want {
			if !strings.Contains(string(raw), want) {
				t.Fatalf("%s missing %q: %s", check.path, want, raw)
			}
		}
	}
}

func TestInertWindowsSetupLifecycle(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux-host replay uses inert files and the exact setup source")
	}
	const base = "0.2.0-qa.20261203.1"
	const next = "0.2.0-qa.20261203.2"
	v1 := buildSetupFixture(t, base, false)
	v2 := buildSetupFixture(t, next, false)
	bad := buildSetupFixture(t, next, true)
	local := t.TempDir()
	parent := filepath.Join(local, "Programs")
	active := filepath.Join(parent, "dotway")
	sentinel := filepath.Join(local, "agent-config-fixture.txt")
	writeFixtureFile(t, sentinel, "keep this user configuration")
	invoke := func(path, arg string, ok bool) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), path, arg)
		cmd.Env = append(os.Environ(), "LOCALAPPDATA="+local)
		out, err := cmd.CombinedOutput()
		if (err == nil) != ok {
			t.Fatalf("%s %q: %v, %s", filepath.Base(path), arg, err, out)
		}
	}
	verify := func(version string) {
		t.Helper()
		for file, expected := range map[string]string{
			filepath.Join(active, "VERSION"):    version + "\n",
			filepath.Join(active, "dotway.exe"): "inert dotway.exe " + version,
			sentinel:                            "keep this user configuration",
		} {
			if raw, err := os.ReadFile(file); err != nil || string(raw) != expected {
				t.Fatalf("%s = %q, %v", filepath.Base(file), raw, err)
			}
		}
	}
	invoke(v1, "-version", true)
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatal("version command touched install directory")
	}
	invoke(v1, "-install", true)
	verify(base)
	invoke(v1, "-no-launch", true)
	verify(base)
	keep, err := filepath.Glob(filepath.Join(parent, ".dotway-retained-*"))
	if err != nil || len(keep) != 0 {
		t.Fatalf("repair created rollback copy: %v %v", keep, err)
	}
	invoke(bad, "-install", false)
	verify(base)
	invoke(v2, "-install", true)
	verify(next)
	invoke(v2, "-rollback", true)
	verify(base)
	invoke(v2, "-rollback", true)
	verify(next)
	retained, err := filepath.Glob(filepath.Join(parent, ".dotway-retained-*"))
	if err != nil || len(retained) != 1 {
		t.Fatalf("retained copies: %v %v", retained, err)
	}
	writeFixtureFile(t, filepath.Join(retained[0], "dotway.exe"), "tampered")
	invoke(v2, "-rollback", false)
	verify(next)

	lock := filepath.Join(parent, ".dotway-setup-lock")
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	invoke(v2, "-uninstall", false)
	verify(next)
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	invoke(v2, "-uninstall", true)
	invoke(v2, "-uninstall", true)
	if _, err := os.Stat(active); !os.IsNotExist(err) {
		t.Fatal("application directory survived uninstall")
	}
	if _, err := os.Stat(retained[0]); !os.IsNotExist(err) {
		t.Fatal("rollback directory survived uninstall")
	}
	if raw, err := os.ReadFile(sentinel); err != nil || string(raw) != "keep this user configuration" {
		t.Fatalf("sentinel changed: %q %v", raw, err)
	}
	if err := os.Symlink(local, active); err != nil {
		t.Fatal(err)
	}
	invoke(v2, "-uninstall", false)
	if _, err := os.Lstat(active); err != nil {
		t.Fatalf("unrecognized directory changed: %v", err)
	}
}

func buildSetupFixture(t *testing.T, version string, tamper bool) string {
	t.Helper()
	dir := t.TempDir()
	template, err := installerTemplate.ReadFile("windows_installer.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, filepath.Join(dir, "setup.go"), string(template))
	helper, err := os.ReadFile("installer_autostart.go")
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, filepath.Join(dir, "installer_autostart.go"), string(helper))
	names := []string{"dotway-agent.exe", "dotway.exe", "THIRD_PARTY_NOTICES.txt", "CORE_THIRD_PARTY_NOTICES.txt"}
	var files []string
	for _, name := range names {
		path := filepath.Join(dir, name)
		writeFixtureFile(t, path, "inert "+name+" "+version)
		files = append(files, path)
	}
	payload := filepath.Join(dir, "payload.zip")
	revision := strings.Repeat("a", 40)
	if err := makePayloadZip(payload, releaseIdentity{Version: version, Revision: revision}, files); err != nil {
		t.Fatal(err)
	}
	if tamper {
		r, err := zip.OpenReader(payload)
		if err != nil {
			t.Fatal(err)
		}
		header := r.File[len(r.File)-1]
		in, err := header.Open()
		if err != nil {
			t.Fatal(err)
		}
		var m payloadManifest
		err = json.NewDecoder(in).Decode(&m)
		in.Close()
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		dst, err := os.Create(payload)
		if err != nil {
			t.Fatal(err)
		}
		w := zip.NewWriter(dst)
		for i, item := range m.Files {
			f, err := w.Create(item.Name)
			if err != nil {
				t.Fatal(err)
			}
			text := "inert " + item.Name + " " + version
			if i == 0 {
				text = "X" + text[1:]
			}
			if _, err := fmt.Fprint(f, text); err != nil {
				t.Fatal(err)
			}
		}
		f, err := w.Create("payload.json")
		if err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(f).Encode(m); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if err := dst.Close(); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "fixture-setup")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-ldflags", "-X main.releaseVersion="+version, "-o", out, "setup.go", "installer_autostart.go")
	cmd.Dir = dir
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture build: %v: %s", err, raw)
	}
	return out
}

func TestInstallerDesktopAutostartPolicy(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want bool
	}{
		"missing":      {"", true},
		"legacy":       {"{\"theme\":\"system\"}", true},
		"explicit-on":  {"{\"launchAtLogin\":true}", true},
		"explicit-off": {"{\"launchAtLogin\":false}", false},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := desktopAutostartDesired([]byte(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("desired = %t, want %t", got, tc.want)
			}
		})
	}
	if _, err := desktopAutostartDesired([]byte("{")); err == nil {
		t.Fatal("invalid preference JSON was accepted")
	}
	if desktopAutostartRegistryName != "dotway" {
		t.Fatalf("registry value name = %q", desktopAutostartRegistryName)
	}
	got := desktopAutostartCommand("C:\\Users\\QA User\\AppData\\Local\\Programs\\dotway\\dotway.exe")
	want := "\"C:\\Users\\QA User\\AppData\\Local\\Programs\\dotway\\dotway.exe\""
	if got != want {
		t.Fatalf("startup command = %q, want %q", got, want)
	}
}

func writeFixtureFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCanonicalReleaseChannel(t *testing.T) {
	raw := []byte(`{"schema":1,"product":"Dotway","components":["dotway-desktop","dotway-agent"],"stable":"2.0.0","rc":"2.0.0-rc.1"}`)
	for version, want := range map[string]string{"2.0.0": "stable", "2.0.0-rc.1": "rc"} {
		got, err := canonicalReleaseChannel(raw, version)
		if err != nil || got != want {
			t.Fatalf("canonicalReleaseChannel(%q)=%q, %v; want %q", version, got, err, want)
		}
	}
	if _, err := canonicalReleaseChannel(raw, "2.0.0-rc.2"); err == nil {
		t.Fatal("non-canonical RC was accepted")
	}
	for _, invalid := range []string{
		`{"schema":1,"product":"Dotway","components":["dotway-agent"],"stable":"2.0.0","rc":"2.0.0-rc.1"}`,
		`{"schema":1,"product":"Dotway","components":["dotway-desktop","dotway-agent"],"stable":"2.0.0","rc":"2.0.0-rc.01"}`,
		`{"schema":1,"product":"Other","components":["dotway-desktop","dotway-agent"],"stable":"2.0.0","rc":"2.0.0-rc.1"}`,
	} {
		if _, err := canonicalReleaseChannel([]byte(invalid), "2.0.0-rc.1"); err == nil {
			t.Fatalf("invalid canonical source accepted: %s", invalid)
		}
	}
}

func TestPayloadManifestSeparatesReleaseAndBuildIdentity(t *testing.T) {
	dir := t.TempDir()
	var files []string
	for _, name := range []string{"dotway-agent.exe", "dotway.exe", "THIRD_PARTY_NOTICES.txt", "CORE_THIRD_PARTY_NOTICES.txt"} {
		path := filepath.Join(dir, name)
		writeFixtureFile(t, path, "fixture "+name)
		files = append(files, path)
	}
	identity := releaseIdentity{
		Version: "2.0.0-rc.1", BuildNumber: 604, Revision: strings.Repeat("b", 40),
		Channel: "rc", BuiltAt: "2026-12-12T03:30:00Z",
	}
	payload := filepath.Join(dir, "payload.zip")
	if err := makePayloadZip(payload, identity, files); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(payload)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	var got payloadManifest
	for _, item := range z.File {
		if item.Name != "payload.json" {
			continue
		}
		in, err := item.Open()
		if err != nil {
			t.Fatal(err)
		}
		err = json.NewDecoder(in).Decode(&got)
		in.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if got.Version != identity.Version || got.BuildNumber != identity.BuildNumber || got.Revision != identity.Revision ||
		got.Channel != identity.Channel || got.BuiltAt != identity.BuiltAt {
		t.Fatalf("payload identity=%+v, want %+v", got, identity)
	}
}
