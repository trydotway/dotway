package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

const testRev = "0123456789abcdef0123456789abcdef01234567"
const testCreated = "2026-12-03T00:00:00Z"

func synthInfo(goos string, deps ...*debug.Module) *debug.BuildInfo {
	return &debug.BuildInfo{
		GoVersion: "go1.27.4",
		Main:      debug.Module{Path: "dotway.dev/agent"},
		Deps:      deps,
		Settings:  []debug.BuildSetting{{Key: "GOOS", Value: goos}, {Key: "GOARCH", Value: "amd64"}, {Key: "CGO_ENABLED", Value: "0"}},
	}
}

func dep(path, version string) *debug.Module {
	return &debug.Module{Path: path, Version: version, Sum: "h1:" + strings.Repeat("A", 43) + "="}
}

func TestEscapeModulePath(t *testing.T) {
	cases := map[string]string{
		"github.com/Microsoft/go-winio": "github.com/!microsoft/go-winio",
		"golang.org/x/sys":              "golang.org/x/sys",
		"example.com/ABC":               "example.com/!a!b!c",
	}
	for in, want := range cases {
		if got := escapeModulePath(in); got != want {
			t.Fatalf("escapeModulePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClassifyLicense(t *testing.T) {
	cases := map[string]string{
		"Apache License\nVersion 2.0, January 2004":                                       "Apache-2.0",
		"Permission is hereby granted, free of charge, to any person obtaining a copy":    "MIT",
		"Redistribution and use in source and binary forms ... Neither the name of Foo":   "BSD-3-Clause",
		"Redistribution and use in source and binary forms, with or without modification": "BSD-2-Clause",
		"Permission to use, copy, modify, and/or distribute this software for any":        "ISC",
		"Mozilla Public License Version 2.0":                                              "MPL-2.0",
		"GNU GENERAL PUBLIC LICENSE Version 3":                                            "GPL-FAMILY",
		"All rights reserved, synthetic proprietary text":                                 "UNCLASSIFIED",
	}
	for text, want := range cases {
		if got := classifyLicense(text); got != want {
			t.Fatalf("classifyLicense(%q) = %q, want %q", text[:20], got, want)
		}
	}
}

func TestDocumentIsDeterministicAndAssertsNoLicenses(t *testing.T) {
	a, err := artifactFromBuildInfo("dotway-agent", 100, strings.Repeat("a", 64), synthInfo("linux", dep("golang.org/x/sys", "v0.50.0"), dep("github.com/Microsoft/go-winio", "v0.6.2")))
	if err != nil {
		t.Fatal(err)
	}
	b, err := artifactFromBuildInfo("dotway-agent.exe", 200, strings.Repeat("b", 64), synthInfo("windows", dep("github.com/Microsoft/go-winio", "v0.6.2"), dep("golang.org/x/sys", "v0.50.0")))
	if err != nil {
		t.Fatal(err)
	}
	first, err := renderDocument([]artifact{a, b}, testRev, testCreated, "Synthetic SBOM")
	if err != nil {
		t.Fatal(err)
	}
	second, err := renderDocument([]artifact{b, a}, testRev, testCreated, "Synthetic SBOM")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("SPDX output depends on input order")
	}
	var doc spdxDocument
	if err = json.Unmarshal(first, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.SPDXVersion != "SPDX-2.3" || doc.CreationInfo.Created != testCreated || len(doc.DocumentDescribes) != 2 {
		t.Fatalf("document header %+v", doc)
	}
	// 2 binaries + 2 unique modules + 1 standard library package.
	if len(doc.Packages) != 5 {
		t.Fatalf("packages %d", len(doc.Packages))
	}
	purls := 0
	for _, p := range doc.Packages {
		if p.LicenseDeclared != "NOASSERTION" || p.LicenseConcluded != "NOASSERTION" {
			t.Fatalf("package %s asserts a license: %+v", p.Name, p)
		}
		for _, ref := range p.ExternalRefs {
			if ref.ReferenceType == "purl" {
				purls++
			}
		}
	}
	if purls != 3 {
		t.Fatalf("expected purls for 2 modules and stdlib, got %d", purls)
	}
	// 2 DESCRIBES + 3 DEPENDS_ON per binary (2 modules + stdlib).
	if len(doc.Relationships) != 8 {
		t.Fatalf("relationships %d", len(doc.Relationships))
	}
	if !strings.HasPrefix(doc.DocumentNamespace, "https://github.com/trydotway/dotway/spdx/"+testRev+"/") {
		t.Fatalf("namespace %q", doc.DocumentNamespace)
	}
}

func TestArtifactRejectsUnverifiedModules(t *testing.T) {
	replaced := dep("example.com/replaced", "v1.0.0")
	replaced.Replace = &debug.Module{Path: "../local"}
	if _, err := artifactFromBuildInfo("x", 1, strings.Repeat("a", 64), synthInfo("linux", replaced)); err == nil {
		t.Fatal("replaced module accepted")
	}
	unsummed := &debug.Module{Path: "example.com/unsummed", Version: "v1.0.0"}
	if _, err := artifactFromBuildInfo("x", 1, strings.Repeat("a", 64), synthInfo("linux", unsummed)); err == nil {
		t.Fatal("module without go.sum hash accepted")
	}
}

func TestLicenseInventoryReadsModuleCache(t *testing.T) {
	cache := t.TempDir()
	winio := filepath.Join(cache, "github.com", "!microsoft", "go-winio@v0.6.2")
	if err := os.MkdirAll(winio, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(winio, "LICENSE"), []byte("Permission is hereby granted, free of charge, to any person"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cache, "example.com", "nolicense@v1.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	rows, err := licenseInventory(cache, []module{{Path: "github.com/Microsoft/go-winio", Version: "v0.6.2"}, {Path: "example.com/nolicense", Version: "v1.0.0"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Module != "example.com/nolicense" || rows[0].Classification != "NO-LICENSE-FILE" {
		t.Fatalf("rows %+v", rows)
	}
	if rows[1].Classification != "MIT" || rows[1].File != "LICENSE" || len(rows[1].FileSHA256) != 64 {
		t.Fatalf("winio row %+v", rows[1])
	}
	var tsv bytes.Buffer
	if err = writeLicenseTSV(&tsv, rows); err != nil || !strings.HasPrefix(tsv.String(), "# heuristic") {
		t.Fatalf("tsv %q err=%v", tsv.String(), err)
	}
	if _, err = licenseInventory(cache, []module{{Path: "example.com/missing", Version: "v9.9.9"}}); err == nil {
		t.Fatal("a module absent from the verified cache was accepted")
	}
}

func TestOptionsRequireReproducibilityInputs(t *testing.T) {
	cache := t.TempDir()
	if _, err := validateOptions(options{cache: cache, sourceRev: testRev}, []string{"bin"}); err == nil {
		t.Fatal("missing -created accepted")
	}
	if _, err := validateOptions(options{cache: cache, created: testCreated, sourceRev: "short"}, []string{"bin"}); err == nil {
		t.Fatal("abbreviated -source-rev accepted")
	}
	if _, err := validateOptions(options{cache: "relative", created: testCreated, sourceRev: testRev}, []string{"bin"}); err == nil {
		t.Fatal("relative -module-cache accepted")
	}
	if _, err := validateOptions(options{cache: cache, created: testCreated, sourceRev: testRev}, nil); err == nil {
		t.Fatal("no binaries accepted")
	}
	if _, err := validateOptions(options{cache: cache, created: testCreated, sourceRev: testRev}, []string{"bin"}); err != nil {
		t.Fatal(err)
	}
}
