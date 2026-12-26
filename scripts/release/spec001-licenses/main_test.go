package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixture is a synthetic module cache, toolchain and repository.
type fixture struct {
	t                   *testing.T
	cache, goroot, repo string
	rows                []row
	arts                []artifact
	pkgs                []pkgDir
	embeds              []embedFile
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const mitText = "MIT License\nCopyright (c) synthetic\nPermission is hereby granted, free of charge...\n"

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, cache: t.TempDir(), goroot: t.TempDir(), repo: t.TempDir()}
	write(t, filepath.Join(f.goroot, "VERSION"), "go1.27.4\ntime 2026\n")
	write(t, filepath.Join(f.goroot, "LICENSE"), "Go license\n")
	write(t, filepath.Join(f.cache, "example.com/!mod@v1.0.0", "LICENSE"), mitText)
	write(t, filepath.Join(f.cache, "example.com/!mod@v1.0.0", "pkg", "a.go"), "package pkg\n")
	write(t, filepath.Join(f.cache, "example.com/!mod@v1.0.0", "pkg", "font.ttf"), "font")
	write(t, filepath.Join(f.repo, "third_party", "SRC-LICENSE"), mitText)
	f.rows = []row{
		{"go", "go1.27.4", "toolchain-license", "LICENSE", sum("Go license\n"), "BSD-3-Clause", "-", "-"},
		{"example.com/Mod", "v1.0.0", "license", "LICENSE", sum(mitText), "MIT", "-", "-"},
		{"example.com/Mod", "v1.0.0", "embedded", "pkg/font.ttf", sum("font"), "Apache-2.0", "-", "font note"},
		{"source:Src", "-", "attribution", "third_party/SRC-LICENSE", sum(mitText), "MIT", "-", "derived"},
	}
	f.arts = []artifact{{name: "dotway-agent-linux-amd64", target: "linux/amd64", goVersion: "go1.27.4", deps: []module{{"example.com/Mod", "v1.0.0"}}}}
	modDir := filepath.Join(f.cache, "example.com/!mod@v1.0.0")
	f.pkgs = []pkgDir{{"example.com/Mod", "v1.0.0", filepath.Join(modDir, "pkg")}}
	f.embeds = []embedFile{
		{"example.com/Mod", "v1.0.0", filepath.Join(modDir, "pkg"), "font.ttf"},
		{"dotway.dev/agent", "", "/src/internal/contracts", "golden.json"},
	}
	return f
}

func (f *fixture) verify() *verifier {
	v := &verifier{o: options{cache: f.cache, goroot: f.goroot, repoRoot: f.repo}, allow: map[string]bool{}, rows: f.rows}
	for _, id := range strings.Split(defaultAllow, ",") {
		v.allow[id] = true
	}
	v.verify(f.arts, f.pkgs, f.embeds)
	return v
}

func expectProblem(t *testing.T, v *verifier, want string) {
	t.Helper()
	for _, p := range v.problems {
		if strings.Contains(p, want) {
			return
		}
	}
	t.Fatalf("no problem containing %q; got %v", want, v.problems)
}

func TestReviewedFixturePasses(t *testing.T) {
	f := newFixture(t)
	v := f.verify()
	if len(v.problems) != 0 {
		t.Fatalf("problems: %v", v.problems)
	}
	notices := string(v.renderNotices(f.arts))
	for _, want := range []string{"Go toolchain go1.27.4", "example.com/Mod v1.0.0 (MIT)", "Linked into: dotway-agent-linux-amd64", "pkg/font.ttf", "font note", "Source attribution: source:Src", "Permission is hereby granted"} {
		if !strings.Contains(notices, want) {
			t.Fatalf("notices lack %q:\n%s", want, notices)
		}
	}
	if again := string(f.verify().renderNotices(f.arts)); again != notices {
		t.Fatal("notices are not deterministic")
	}
	if !strings.Contains(string(v.renderReport(f.arts)), "embedded-first-party\tdotway.dev/agent\tgolden.json") {
		t.Fatal("first-party embedded file not recorded")
	}
}

func TestAllowListIsEnforced(t *testing.T) {
	f := newFixture(t)
	f.rows[1].SPDX = "GPL-3.0-only"
	expectProblem(t, f.verify(), "GPL-3.0-only is not an approved license")
}

func TestChangedLicenseTextFails(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.cache, "example.com/!mod@v1.0.0", "LICENSE"), mitText+"Additional restriction.\n")
	expectProblem(t, f.verify(), "differs from the reviewed")
}

func TestUnreviewedNoticeFails(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.cache, "example.com/!mod@v1.0.0", "NOTICE"), "Attribution\n")
	expectProblem(t, f.verify(), "legal file NOTICE has not been reviewed")
}

func TestModuleSetMustMatchInBothDirections(t *testing.T) {
	f := newFixture(t)
	f.arts[0].deps = append(f.arts[0].deps, module{"example.com/other", "v2.0.0"})
	expectProblem(t, f.verify(), "example.com/other@v2.0.0 is not in the verified module cache")
	f = newFixture(t)
	f.rows = append(f.rows, row{"example.com/stale", "v1.0.0", "license", "LICENSE", sum(mitText), "MIT", "-", "-"})
	expectProblem(t, f.verify(), "stale review")
}

func TestNestedLegalFilesInLinkedPackages(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.cache, "example.com/!mod@v1.0.0", "pkg", "COPYING"), "other terms\n")
	expectProblem(t, f.verify(), "unreviewed legal file pkg/COPYING")

	f = newFixture(t)
	write(t, filepath.Join(f.cache, "example.com/!mod@v1.0.0", "pkg", "COPYING"), "WTFPL\n")
	f.rows = append(f.rows, row{"example.com/Mod", "v1.0.0", "nested-unlinked", "pkg/COPYING", sum("WTFPL\n"), "WTFPL", "-", "-"})
	expectProblem(t, f.verify(), "reviewed as unlinked, but package directory pkg is linked")
}

func TestEmbeddedFilesMustBeReviewed(t *testing.T) {
	f := newFixture(t)
	f.rows = f.rows[:2:2]
	f.rows = append(f.rows, row{"source:Src", "-", "attribution", "third_party/SRC-LICENSE", sum(mitText), "MIT", "-", "derived"})
	expectProblem(t, f.verify(), "embedded file pkg/font.ttf has not been reviewed")

	f = newFixture(t)
	f.embeds = f.embeds[1:]
	expectProblem(t, f.verify(), "which no binary embeds (stale review)")
}

func TestToolchainAndAttributionAreVerified(t *testing.T) {
	f := newFixture(t)
	f.arts[0].goVersion = "go1.26.11"
	expectProblem(t, f.verify(), "binaries were built with [go1.26.11]")

	f = newFixture(t)
	write(t, filepath.Join(f.repo, "third_party", "SRC-LICENSE"), "changed\n")
	expectProblem(t, f.verify(), "attribution source:Src")
}

func TestEmbeddedDataWithUnestablishedTermsIsReportedOpen(t *testing.T) {
	f := newFixture(t)
	f.rows[2] = row{"example.com/Mod", "v1.0.0", "embedded-data", "pkg/font.ttf", sum("font"), "NOASSERTION", "OPEN: publisher terms not established", "data note"}
	v := f.verify()
	if len(v.problems) != 0 {
		t.Fatalf("problems: %v", v.problems)
	}
	if open := v.openItems(); len(open) != 1 || !strings.Contains(open[0], "pkg/font.ttf") {
		t.Fatalf("open items: %v", open)
	}
	if !strings.Contains(string(v.renderNotices(f.arts)), "Redistribution terms not established") {
		t.Fatal("notices do not state that the terms are open")
	}
	if !strings.Contains(string(v.renderReport(f.arts)), "OPEN\texample.com/Mod v1.0.0 pkg/font.ttf") {
		t.Fatal("report does not list the open item")
	}
	f.rows[2].SPDX = "Apache-2.0"
	expectProblem(t, f.verify(), "must record NOASSERTION and an OPEN obligation")
	f = newFixture(t)
	f.rows[2].SPDX = "NOASSERTION" // a plain embedded row must carry an approved license
	expectProblem(t, f.verify(), "NOASSERTION is not an approved license")
	f = newFixture(t)
	f.rows[2].Kind = "embedded-data"
	f.rows[2].SPDX, f.rows[2].Obligation = "NOASSERTION", "OPEN: x"
	write(t, filepath.Join(f.cache, "example.com/!mod@v1.0.0", "pkg", "font.ttf"), "changed")
	expectProblem(t, f.verify(), "differs from the reviewed")
}
