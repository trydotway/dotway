// Command spec001-sbom writes a reproducible SPDX 2.3 inventory for Dotway Go
// binaries from their embedded build metadata, plus an optional heuristic
// license-file inventory. It uses only the standard library.
//
// Identical binaries, module cache, -source-rev and -created produce
// byte-identical output. License fields in the SPDX document are NOASSERTION:
// license classification is heuristic and legal approval is a separate gate
// (Spec001 T050).
//
// Usage:
//
//	go run ./scripts/release/spec001-sbom/main.go \
//	  -module-cache "$(go env GOMODCACHE)" -source-rev <40-hex SHA> \
//	  -created <RFC3339 UTC> [-name NAME] [-licenses out.tsv] BINARY...
package main

import (
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"time"
	"unicode"
)

type options struct {
	cache, sourceRev, created, name, licenses string
}

type module struct {
	Path, Version, Sum string
}

type artifact struct {
	name, goos, goarch, goVersion, sha256 string
	size                                  int64
	deps                                  []module
}

type spdxChecksum struct {
	Algorithm     string `json:"algorithm"`
	ChecksumValue string `json:"checksumValue"`
}

type spdxExternalRef struct {
	ReferenceCategory string `json:"referenceCategory"`
	ReferenceType     string `json:"referenceType"`
	ReferenceLocator  string `json:"referenceLocator"`
}

type spdxPackage struct {
	SPDXID           string            `json:"SPDXID"`
	Name             string            `json:"name"`
	VersionInfo      string            `json:"versionInfo"`
	DownloadLocation string            `json:"downloadLocation"`
	FilesAnalyzed    bool              `json:"filesAnalyzed"`
	LicenseConcluded string            `json:"licenseConcluded"`
	LicenseDeclared  string            `json:"licenseDeclared"`
	CopyrightText    string            `json:"copyrightText"`
	Checksums        []spdxChecksum    `json:"checksums,omitempty"`
	ExternalRefs     []spdxExternalRef `json:"externalRefs,omitempty"`
	Description      string            `json:"description,omitempty"`
	Comment          string            `json:"comment,omitempty"`
}

type spdxRelationship struct {
	SPDXElementID      string `json:"spdxElementId"`
	RelationshipType   string `json:"relationshipType"`
	RelatedSPDXElement string `json:"relatedSpdxElement"`
}

type spdxDocument struct {
	SPDXVersion       string `json:"spdxVersion"`
	DataLicense       string `json:"dataLicense"`
	SPDXID            string `json:"SPDXID"`
	Name              string `json:"name"`
	DocumentNamespace string `json:"documentNamespace"`
	CreationInfo      struct {
		Created  string   `json:"created"`
		Creators []string `json:"creators"`
	} `json:"creationInfo"`
	DocumentDescribes []string           `json:"documentDescribes"`
	Packages          []spdxPackage      `json:"packages"`
	Relationships     []spdxRelationship `json:"relationships"`
}

type licenseRow struct {
	Module, Version, Classification, File, FileSHA256 string
}

func main() {
	var opts options
	flag.StringVar(&opts.cache, "module-cache", "", "absolute path of the verified Go module cache (go env GOMODCACHE)")
	flag.StringVar(&opts.sourceRev, "source-rev", "", "full 40-hex source commit the binaries were built from")
	flag.StringVar(&opts.created, "created", "", "RFC3339 UTC creation time, e.g. the commit time, for reproducible output")
	flag.StringVar(&opts.name, "name", "Dotway Spec001 linked artifact dependencies", "SPDX document name")
	flag.StringVar(&opts.licenses, "licenses", "", "optional path for the heuristic license-file inventory (TSV)")
	flag.Parse()
	if err := run(os.Stdout, opts, flag.Args()); err != nil {
		log.Fatal(err)
	}
}

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

func validateOptions(opts options, binaries []string) (options, error) {
	if !filepath.IsAbs(opts.cache) {
		return opts, errors.New("-module-cache must be an absolute path")
	}
	if !fullSHA.MatchString(opts.sourceRev) {
		return opts, errors.New("-source-rev must be a full 40-hex commit SHA")
	}
	created, err := time.Parse(time.RFC3339, opts.created)
	if err != nil {
		return opts, errors.New("-created must be an RFC3339 time; pass the commit time for reproducible output")
	}
	opts.created = created.UTC().Format(time.RFC3339)
	if len(binaries) == 0 {
		return opts, errors.New("provide at least one Go binary")
	}
	return opts, nil
}

func run(out io.Writer, opts options, binaries []string) error {
	opts, err := validateOptions(opts, binaries)
	if err != nil {
		return err
	}
	arts := make([]artifact, 0, len(binaries))
	for _, path := range binaries {
		a, err := loadArtifact(path)
		if err != nil {
			return err
		}
		arts = append(arts, a)
	}
	doc, err := renderDocument(arts, opts.sourceRev, opts.created, opts.name)
	if err != nil {
		return err
	}
	if opts.licenses != "" {
		rows, err := licenseInventory(opts.cache, uniqueModules(arts))
		if err != nil {
			return err
		}
		f, err := os.Create(opts.licenses)
		if err != nil {
			return err
		}
		if err = writeLicenseTSV(f, rows); err != nil {
			f.Close()
			return err
		}
		if err = f.Close(); err != nil {
			return err
		}
	}
	_, err = out.Write(doc)
	return err
}

func loadArtifact(path string) (artifact, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return artifact{}, err
	}
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return artifact{}, fmt.Errorf("read Go build metadata for %s: %w", filepath.Base(path), err)
	}
	sum := sha256.Sum256(raw)
	return artifactFromBuildInfo(filepath.Base(path), int64(len(raw)), hex.EncodeToString(sum[:]), info)
}

func artifactFromBuildInfo(name string, size int64, sum string, info *debug.BuildInfo) (artifact, error) {
	a := artifact{name: name, size: size, sha256: sum, goVersion: info.GoVersion}
	for _, s := range info.Settings {
		switch s.Key {
		case "GOOS":
			a.goos = s.Value
		case "GOARCH":
			a.goarch = s.Value
		}
	}
	if a.goos == "" || a.goarch == "" {
		return artifact{}, fmt.Errorf("%s lacks GOOS/GOARCH build settings", name)
	}
	for _, m := range info.Deps {
		if m.Replace != nil || m.Sum == "" {
			return artifact{}, fmt.Errorf("unverified linked module %s in %s (replaced or missing go.sum hash)", m.Path, name)
		}
		a.deps = append(a.deps, module{Path: m.Path, Version: m.Version, Sum: m.Sum})
	}
	return a, nil
}

func spdxID(kind, key string) string {
	sum := sha256.Sum256([]byte(kind + "|" + key))
	return "SPDXRef-" + hex.EncodeToString(sum[:])[:24]
}

func renderDocument(arts []artifact, rev, created, name string) ([]byte, error) {
	sorted := append([]artifact(nil), arts...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].name != sorted[j].name {
			return sorted[i].name < sorted[j].name
		}
		return sorted[i].sha256 < sorted[j].sha256
	})
	packages := map[string]spdxPackage{}
	var describes []string
	var rels []spdxRelationship
	for _, a := range sorted {
		label := fmt.Sprintf("%s (%s/%s)", a.name, a.goos, a.goarch)
		id := spdxID("artifact", label+"|"+a.sha256)
		packages[id] = spdxPackage{
			SPDXID: id, Name: label, VersionInfo: rev, DownloadLocation: "NOASSERTION",
			LicenseConcluded: "NOASSERTION", LicenseDeclared: "NOASSERTION", CopyrightText: "NOASSERTION",
			Checksums:   []spdxChecksum{{Algorithm: "SHA256", ChecksumValue: a.sha256}},
			Description: fmt.Sprintf("Exact %s/%s binary, %s, %d bytes.", a.goos, a.goarch, a.goVersion, a.size),
		}
		describes = append(describes, id)
		rels = append(rels, spdxRelationship{"SPDXRef-DOCUMENT", "DESCRIBES", id})
		stdID := spdxID("stdlib", a.goVersion)
		packages[stdID] = spdxPackage{
			SPDXID: stdID, Name: "Go standard library", VersionInfo: a.goVersion, DownloadLocation: "NOASSERTION",
			LicenseConcluded: "NOASSERTION", LicenseDeclared: "NOASSERTION", CopyrightText: "NOASSERTION",
			ExternalRefs: []spdxExternalRef{{"PACKAGE-MANAGER", "purl", "pkg:golang/stdlib@" + a.goVersion}},
		}
		rels = append(rels, spdxRelationship{id, "DEPENDS_ON", stdID})
		for _, m := range a.deps {
			modID := spdxID("module", m.Path+"@"+m.Version)
			packages[modID] = spdxPackage{
				SPDXID: modID, Name: m.Path, VersionInfo: m.Version, DownloadLocation: "NOASSERTION",
				LicenseConcluded: "NOASSERTION", LicenseDeclared: "NOASSERTION", CopyrightText: "NOASSERTION",
				ExternalRefs: []spdxExternalRef{{"PACKAGE-MANAGER", "purl", "pkg:golang/" + m.Path + "@" + m.Version}},
				Comment:      "go.sum " + m.Sum,
			}
			rels = append(rels, spdxRelationship{id, "DEPENDS_ON", modID})
		}
	}
	ids := make([]string, 0, len(packages))
	for id := range packages {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	sort.Strings(describes)
	sort.Slice(rels, func(i, j int) bool {
		a, b := rels[i], rels[j]
		if a.SPDXElementID != b.SPDXElementID {
			return a.SPDXElementID < b.SPDXElementID
		}
		if a.RelationshipType != b.RelationshipType {
			return a.RelationshipType < b.RelationshipType
		}
		return a.RelatedSPDXElement < b.RelatedSPDXElement
	})
	digest := sha256.New()
	var doc spdxDocument
	for _, id := range ids {
		p := packages[id]
		doc.Packages = append(doc.Packages, p)
		fmt.Fprintf(digest, "%s %s %s", p.SPDXID, p.VersionInfo, p.Comment)
		for _, c := range p.Checksums {
			fmt.Fprint(digest, " ", c.ChecksumValue)
		}
		fmt.Fprintln(digest)
	}
	doc.SPDXVersion, doc.DataLicense, doc.SPDXID, doc.Name = "SPDX-2.3", "CC0-1.0", "SPDXRef-DOCUMENT", name
	doc.DocumentNamespace = fmt.Sprintf("https://github.com/trydotway/dotway/spdx/%s/%s-%s", rev, slug(name), hex.EncodeToString(digest.Sum(nil))[:12])
	doc.CreationInfo.Created = created
	doc.CreationInfo.Creators = []string{"Tool: dotway-spec001-sbom"}
	doc.DocumentDescribes = describes
	doc.Relationships = rels
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func uniqueModules(arts []artifact) []module {
	seen := map[string]module{}
	for _, a := range arts {
		for _, m := range a.deps {
			seen[m.Path+"@"+m.Version] = m
		}
	}
	out := make([]module, 0, len(seen))
	for _, m := range seen {
		out = append(out, m)
	}
	return out
}

// escapeModulePath applies the module cache case encoding: each uppercase
// letter becomes '!' followed by its lowercase form.
func escapeModulePath(path string) string {
	var b strings.Builder
	for _, r := range path {
		if unicode.IsUpper(r) {
			b.WriteByte('!')
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|unlicense)([._-].*)?$`)

func licenseInventory(cache string, mods []module) ([]licenseRow, error) {
	rows := make([]licenseRow, 0, len(mods))
	for _, m := range mods {
		dir := filepath.Join(cache, filepath.FromSlash(escapeModulePath(m.Path)+"@"+escapeModulePath(m.Version)))
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("module %s@%s is not in the verified module cache: %w", m.Path, m.Version, err)
		}
		row := licenseRow{Module: m.Path, Version: m.Version, Classification: "NO-LICENSE-FILE"}
		var names []string
		for _, e := range entries {
			if e.Type().IsRegular() && licenseFile.MatchString(e.Name()) {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		if len(names) != 0 {
			raw, err := os.ReadFile(filepath.Join(dir, names[0]))
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(raw)
			if len(raw) > 64*1024 {
				raw = raw[:64*1024]
			}
			row.Classification, row.File, row.FileSHA256 = classifyLicense(string(raw)), names[0], hex.EncodeToString(sum[:])
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Module != rows[j].Module {
			return rows[i].Module < rows[j].Module
		}
		return rows[i].Version < rows[j].Version
	})
	return rows, nil
}

// classifyLicense is a heuristic over well-known license texts. It is an
// inventory aid, not a legal determination.
func classifyLicense(text string) string {
	t := strings.Join(strings.Fields(strings.ToLower(text)), " ")
	switch {
	case strings.Contains(t, "apache license"):
		return "Apache-2.0"
	case strings.Contains(t, "permission is hereby granted, free of charge"):
		return "MIT"
	case strings.Contains(t, "redistribution and use in source and binary forms"):
		if strings.Contains(t, "neither the name") || strings.Contains(t, "names of its contributors") {
			return "BSD-3-Clause"
		}
		return "BSD-2-Clause"
	case strings.Contains(t, "permission to use, copy, modify, and/or distribute"), strings.Contains(t, "permission to use, copy, modify, and distribute"):
		return "ISC"
	case strings.Contains(t, "mozilla public license"):
		return "MPL-2.0"
	case strings.Contains(t, "gnu general public license"), strings.Contains(t, "gnu lesser general public"), strings.Contains(t, "gnu affero"):
		return "GPL-FAMILY"
	default:
		return "UNCLASSIFIED"
	}
}

func writeLicenseTSV(w io.Writer, rows []licenseRow) error {
	if _, err := fmt.Fprintln(w, "# heuristic license-file classification; not a legal determination (Spec001 T050 approval remains open)"); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "module\tversion\tclassification\tfile\tfile_sha256"); err != nil {
		return err
	}
	for _, r := range rows {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.Module, r.Version, r.Classification, r.File, r.FileSHA256); err != nil {
			return err
		}
	}
	return nil
}
