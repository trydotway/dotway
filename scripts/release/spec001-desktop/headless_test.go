package main

import (
	"archive/zip"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestParseEdition(t *testing.T) {
	for _, tc := range []struct {
		input             string
		desktop, headless bool
	}{
		{input: "desktop", desktop: true},
		{input: " HEADLESS ", headless: true},
		{input: "All", desktop: true, headless: true},
	} {
		desktop, headless, err := parseEdition(tc.input)
		if err != nil || desktop != tc.desktop || headless != tc.headless {
			t.Fatalf("parseEdition(%q)=%v/%v,%v; want %v/%v", tc.input, desktop, headless, err, tc.desktop, tc.headless)
		}
	}
	for _, input := range []string{"", "cli", "desktop,headless"} {
		if _, _, err := parseEdition(input); err == nil {
			t.Fatalf("parseEdition(%q) succeeded", input)
		}
	}
}

func TestSBOMBuildProfileByEdition(t *testing.T) {
	source := t.TempDir()
	for _, name := range []string{"dotway-agent", "dotway-desktop"} {
		if err := os.MkdirAll(filepath.Join(source, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name                       string
		desktop, headless          bool
		wantName, wantDirComponent string
	}{
		{name: "desktop", desktop: true, wantName: "Dotway desktop linux-amd64", wantDirComponent: "dotway-desktop"},
		{name: "headless", headless: true, wantName: "Dotway headless linux-amd64", wantDirComponent: "dotway-agent"},
		{name: "all", desktop: true, headless: true, wantName: "Dotway desktop and headless linux-amd64", wantDirComponent: "dotway-agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotName, gotDir, err := sbomBuildProfile(source, "linux-amd64", tc.desktop, tc.headless)
			if err != nil {
				t.Fatal(err)
			}
			if gotName != tc.wantName || gotDir != filepath.Join(source, tc.wantDirComponent) {
				t.Fatalf("profile=%q/%q want %q/%q", gotName, gotDir, tc.wantName, filepath.Join(source, tc.wantDirComponent))
			}
		})
	}

	headlessOnly := t.TempDir()
	if err := os.MkdirAll(filepath.Join(headlessOnly, "dotway-agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, dir, err := sbomBuildProfile(headlessOnly, "linux-amd64", false, true); err != nil || dir != filepath.Join(headlessOnly, "dotway-agent") {
		t.Fatalf("headless-only source profile=%q, %v", dir, err)
	}
	if _, _, err := sbomBuildProfile(headlessOnly, "linux-amd64", true, false); err == nil {
		t.Fatal("desktop SBOM accepted a source tree without dotway-desktop")
	}
	if _, _, err := sbomBuildProfile(source, "linux-amd64", false, false); err == nil {
		t.Fatal("SBOM profile accepted no artifact edition")
	}
}

func TestHeadlessReadmeDocumentsLinuxSystemScope(t *testing.T) {
	identity := releaseIdentity{Version: "2.0.0-rc.9", Revision: strings.Repeat("a", 40)}
	linux := headlessReadme(identity, "linux")
	for _, want := range []string{
		"native Go package",
		"--scope system",
		"--run-as-user USER",
		"mode-0700 state directory",
		"stop disables it",
		"Source revision: " + identity.Revision,
	} {
		if !strings.Contains(linux, want) {
			t.Fatalf("Linux Headless README missing %q: %s", want, linux)
		}
	}
	if other := headlessReadme(identity, "windows"); strings.Contains(other, "--scope system") {
		t.Fatalf("non-Linux README advertised Linux systemd scope: %s", other)
	}
}

func TestHeadlessArchiveContract(t *testing.T) {
	root := t.TempDir()
	binaryName := "dotway"
	for name, body := range map[string]string{
		binaryName:                     "synthetic native binary",
		"THIRD_PARTY_NOTICES.txt":      "third party notices",
		"CORE_THIRD_PARTY_NOTICES.txt": "core notices",
		"README.txt":                   "headless instructions",
	} {
		mode := os.FileMode(0o444)
		if name == binaryName {
			mode = 0o755
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	manifest := headlessManifest{
		Schema: 1, Product: "dotway", Edition: "headless", Version: "2.0.0-rc.9", BuildNumber: 999,
		Revision: strings.Repeat("a", 40), Channel: "rc", BuiltAt: "2026-12-19T00:00:00Z", Platform: "linux", Arch: "amd64",
		Files: []payloadFile{{Name: binaryName, Bytes: 23, SHA256: strings.Repeat("b", 64)}},
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "headless.json"), append(raw, '\n'), 0o444); err != nil {
		t.Fatal(err)
	}

	archive := filepath.Join(t.TempDir(), "headless.zip")
	if err := writeHeadlessArchive(archive, root, binaryName); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	var names []string
	for _, item := range z.File {
		names = append(names, item.Name)
		if item.Name == "dotway-headless/"+binaryName {
			if got := item.Mode().Perm(); got != 0o755 {
				t.Fatalf("binary mode=%o", got)
			}
		} else if got := item.Mode().Perm(); got != 0o444 {
			t.Fatalf("%s mode=%o", item.Name, got)
		}
		if item.Name == "dotway-headless/headless.json" {
			in, err := item.Open()
			if err != nil {
				t.Fatal(err)
			}
			var got headlessManifest
			err = json.NewDecoder(in).Decode(&got)
			_ = in.Close()
			if err != nil || got.Edition != "headless" || got.Platform != "linux" || got.Arch != "amd64" || got.Revision != manifest.Revision {
				t.Fatalf("headless manifest=%+v err=%v", got, err)
			}
		}
	}
	sort.Strings(names)
	want := []string{
		"dotway-headless/CORE_THIRD_PARTY_NOTICES.txt",
		"dotway-headless/README.txt",
		"dotway-headless/THIRD_PARTY_NOTICES.txt",
		"dotway-headless/dotway",
		"dotway-headless/headless.json",
	}
	if strings.Join(names, "\n") != strings.Join(want, "\n") {
		t.Fatalf("archive names=%v want=%v", names, want)
	}
}
