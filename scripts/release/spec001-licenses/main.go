// Command spec001-licenses verifies the third-party license obligations of
// exact Dotway Core binaries against a reviewed ledger and writes the
// corresponding third-party notices (Spec001 T050). It uses only the standard
// library.
//
// The ledger records a human review: for every legal file of every linked
// module (license, NOTICE, PATENTS), every embedded third-party file and every
// nested legal file shown to be unlinked, it pins the file's SHA-256 and the
// reviewed SPDX identifier and obligation. The tool fails closed when:
//   - the linked module set (from each binary's embedded build metadata) and
//     the reviewed set differ in either direction;
//   - a legal file is unreviewed, missing or changed;
//   - a license identifier is outside the approved allow-list;
//   - a linked package directory holds an unreviewed legal file, or a file
//     reviewed as unlinked sits in a linked package;
//   - an embedded third-party file is unreviewed or changed;
//   - the Go toolchain or a source attribution file differs from the review.
//
// The allow-list is an approval of license families, not compliance evidence;
// compliance is the verified match plus delivery of the generated notices.
//
// Usage:
//
//	go run ./scripts/release/spec001-licenses/main.go -module-cache DIR -goroot DIR \
//	  -reviewed LEDGER.tsv -repo-root DIR -packages PKGS.tsv -embeds EMBEDS.tsv \
//	  -notices OUT.txt -report OUT.tsv BINARY...
package main

import (
	"bufio"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

const defaultAllow = "Apache-2.0,BSD-2-Clause,BSD-3-Clause,ISC,MIT"

type options struct {
	cache, goroot, reviewed, repoRoot, packages, embeds, notices, report, allow string
}

type module struct{ Path, Version string }

type artifact struct {
	name, target, goVersion, sha256 string
	deps                            []module
}

// row is one reviewed ledger entry.
type row struct {
	Module, Version, Kind, File, SHA256, SPDX, Obligation, Note string
}

type pkgDir struct{ Module, Version, Dir string }

type embedFile struct{ Module, Version, Dir, File string }

var legalName = regexp.MustCompile(`(?i)^(licen[cs]e|copying|unlicense|notice|patents)([._-].*)?$`)

func main() {
	var o options
	flag.StringVar(&o.cache, "module-cache", "", "verified Go module cache (go env GOMODCACHE)")
	flag.StringVar(&o.goroot, "goroot", "", "GOROOT of the toolchain that built the binaries")
	flag.StringVar(&o.reviewed, "reviewed", "", "reviewed license ledger (TSV)")
	flag.StringVar(&o.repoRoot, "repo-root", "", "repository root for source attribution files")
	flag.StringVar(&o.packages, "packages", "", "linked packages: module<TAB>version<TAB>dir per line (go list -deps)")
	flag.StringVar(&o.embeds, "embeds", "", "embedded files: module<TAB>version<TAB>dir<TAB>file per line (go list -deps)")
	flag.StringVar(&o.notices, "notices", "", "output path for the third-party notices")
	flag.StringVar(&o.report, "report", "", "output path for the verification report (TSV)")
	flag.StringVar(&o.allow, "allow", defaultAllow, "comma-separated approved SPDX identifiers")
	flag.Parse()
	problems, open, err := run(o, flag.Args())
	if err != nil {
		log.Fatal(err)
	}
	for _, p := range problems {
		fmt.Println("FAIL", p)
	}
	for _, item := range open {
		fmt.Println("OPEN", item)
	}
	// Open items are third-party data whose terms are not established. They
	// are verified byte-for-byte but are never counted as license compliance.
	fmt.Printf("spec001_license_open_items=%d\n", len(open))
	if len(problems) != 0 {
		fmt.Printf("spec001_license_verification=FAIL problems=%d\n", len(problems))
		os.Exit(1)
	}
	fmt.Println("spec001_license_verification=PASS")
}

func run(o options, binaries []string) (problems, open []string, err error) {
	for name, v := range map[string]string{"-module-cache": o.cache, "-goroot": o.goroot, "-reviewed": o.reviewed, "-repo-root": o.repoRoot, "-packages": o.packages, "-embeds": o.embeds, "-notices": o.notices, "-report": o.report} {
		if v == "" {
			return nil, nil, fmt.Errorf("%s is required", name)
		}
	}
	if len(binaries) == 0 {
		return nil, nil, errors.New("provide the exact binaries to verify")
	}
	var arts []artifact
	for _, b := range binaries {
		a, err := loadArtifact(b)
		if err != nil {
			return nil, nil, err
		}
		arts = append(arts, a)
	}
	rows, err := readLedger(o.reviewed)
	if err != nil {
		return nil, nil, err
	}
	pkgs, err := readPackages(o.packages)
	if err != nil {
		return nil, nil, err
	}
	embeds, err := readEmbeds(o.embeds)
	if err != nil {
		return nil, nil, err
	}
	v := verifier{o: o, allow: map[string]bool{}, rows: rows}
	for _, id := range strings.Split(o.allow, ",") {
		v.allow[strings.TrimSpace(id)] = true
	}
	v.verify(arts, pkgs, embeds)
	if err = os.WriteFile(o.notices, v.renderNotices(arts), 0o644); err != nil {
		return nil, nil, err
	}
	if err = os.WriteFile(o.report, v.renderReport(arts), 0o644); err != nil {
		return nil, nil, err
	}
	return v.problems, v.openItems(), nil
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
	a := artifact{name: filepath.Base(path), goVersion: info.GoVersion, sha256: hex.EncodeToString(sum[:])}
	var goos, goarch string
	for _, s := range info.Settings {
		switch s.Key {
		case "GOOS":
			goos = s.Value
		case "GOARCH":
			goarch = s.Value
		}
	}
	a.target = goos + "/" + goarch
	for _, m := range info.Deps {
		if m.Replace != nil || m.Sum == "" {
			return artifact{}, fmt.Errorf("unverified linked module %s in %s", m.Path, a.name)
		}
		a.deps = append(a.deps, module{m.Path, m.Version})
	}
	return a, nil
}

func readTSV(path string, fields int) ([][]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out [][]string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != fields {
			return nil, fmt.Errorf("%s:%d: want %d tab-separated fields, got %d", filepath.Base(path), n, fields, len(cols))
		}
		out = append(out, cols)
	}
	return out, sc.Err()
}

func readLedger(path string) ([]row, error) {
	recs, err := readTSV(path, 8)
	if err != nil {
		return nil, err
	}
	var rows []row
	for i, c := range recs {
		if i == 0 && c[0] == "module" {
			continue
		}
		rows = append(rows, row{c[0], c[1], c[2], c[3], c[4], c[5], c[6], c[7]})
	}
	return rows, nil
}

func readPackages(path string) ([]pkgDir, error) {
	recs, err := readTSV(path, 3)
	if err != nil {
		return nil, err
	}
	out := make([]pkgDir, 0, len(recs))
	for _, c := range recs {
		out = append(out, pkgDir{c[0], c[1], c[2]})
	}
	return out, nil
}

func readEmbeds(path string) ([]embedFile, error) {
	recs, err := readTSV(path, 4)
	if err != nil {
		return nil, err
	}
	out := make([]embedFile, 0, len(recs))
	for _, c := range recs {
		out = append(out, embedFile{c[0], c[1], c[2], c[3]})
	}
	return out, nil
}

// escapeModulePath applies the module cache case encoding.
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

func fileSHA(path string) (string, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), raw, nil
}

type verifier struct {
	o        options
	allow    map[string]bool
	rows     []row
	problems []string
	checked  []string // report lines
	texts    map[string][]byte
}

// openItems lists reviewed embedded data whose terms are not established.
func (v *verifier) openItems() []string {
	var out []string
	for _, r := range v.rows {
		if r.Kind == "embedded-data" {
			out = append(out, fmt.Sprintf("%s %s %s: %s", r.Module, r.Version, r.File, r.Obligation))
		}
	}
	sort.Strings(out)
	return out
}

func (v *verifier) fail(format string, args ...any) {
	v.problems = append(v.problems, fmt.Sprintf(format, args...))
}

func (v *verifier) moduleDir(m module) string {
	return filepath.Join(v.o.cache, filepath.FromSlash(escapeModulePath(m.Path)+"@"+escapeModulePath(m.Version)))
}

func (v *verifier) rowsFor(m module, kinds ...string) []row {
	want := map[string]bool{}
	for _, k := range kinds {
		want[k] = true
	}
	var out []row
	for _, r := range v.rows {
		if r.Module == m.Path && r.Version == m.Version && want[r.Kind] {
			out = append(out, r)
		}
	}
	return out
}

// checkFile verifies one reviewed file and keeps its text for the notices.
func (v *verifier) checkFile(r row, path string) {
	sum, raw, err := fileSHA(path)
	switch {
	case err != nil:
		v.fail("%s %s %s: reviewed file unreadable: %v", r.Kind, r.Module, r.File, err)
	case sum != r.SHA256:
		v.fail("%s %s %s: SHA-256 %s differs from the reviewed %s", r.Kind, r.Module, r.File, sum, r.SHA256)
	default:
		v.texts[r.Module+"@"+r.Version+"/"+r.File] = raw
		v.checked = append(v.checked, fmt.Sprintf("%s\t%s@%s\t%s\t%s\tPASS", r.Kind, r.Module, r.Version, r.File, r.SPDX))
	}
}

func (v *verifier) verify(arts []artifact, pkgs []pkgDir, embeds []embedFile) {
	v.texts = map[string][]byte{}
	linked := map[module]bool{}
	goVersions := map[string]bool{}
	for _, a := range arts {
		goVersions[a.goVersion] = true
		for _, m := range a.deps {
			linked[m] = true
		}
	}

	// Toolchain: every binary links the standard library and runtime.
	toolVersion := ""
	if raw, err := os.ReadFile(filepath.Join(v.o.goroot, "VERSION")); err == nil {
		toolVersion = strings.TrimSpace(strings.SplitN(string(raw), "\n", 2)[0])
	}
	if len(goVersions) != 1 || !goVersions[toolVersion] {
		v.fail("binaries were built with %v, but -goroot is %q", keys(goVersions), toolVersion)
	}
	tool := module{"go", toolVersion}
	if len(v.rowsFor(tool, "toolchain-license")) == 0 {
		v.fail("no reviewed toolchain license for %s", toolVersion)
	}
	for _, r := range v.rowsFor(tool, "toolchain-license", "toolchain-patents") {
		v.checkFile(r, filepath.Join(v.o.goroot, r.File))
	}

	// Linked modules and their root legal files.
	reviewedModules := map[module]bool{}
	for _, r := range v.rows {
		switch r.Kind {
		case "license", "notice", "patents", "embedded", "embedded-data", "nested-linked", "nested-unlinked":
			reviewedModules[module{r.Module, r.Version}] = true
		}
		// embedded-data: third-party data whose terms are not established. It
		// must say so (NOASSERTION, an OPEN obligation) and is reported open.
		if r.Kind == "embedded-data" && (r.SPDX != "NOASSERTION" || !strings.HasPrefix(r.Obligation, "OPEN")) {
			v.fail("embedded-data %s %s must record NOASSERTION and an OPEN obligation until its terms are established", r.Module, r.File)
		}
		switch r.Kind {
		case "license", "nested-linked", "toolchain-license", "attribution", "embedded":
			if !v.allow[r.SPDX] {
				v.fail("%s %s %s: %s is not an approved license", r.Kind, r.Module, r.File, r.SPDX)
			}
		}
	}
	for m := range reviewedModules {
		if !linked[m] {
			v.fail("ledger reviews %s@%s, which no binary links (stale review)", m.Path, m.Version)
		}
	}
	for _, m := range sortedModules(linked) {
		dir := v.moduleDir(m)
		entries, err := os.ReadDir(dir)
		if err != nil {
			v.fail("module %s@%s is not in the verified module cache: %v", m.Path, m.Version, err)
			continue
		}
		found := map[string]bool{}
		for _, e := range entries {
			if e.Type().IsRegular() && legalName.MatchString(e.Name()) {
				found[e.Name()] = true
			}
		}
		reviewed := map[string]bool{}
		licenses := 0
		for _, r := range v.rowsFor(m, "license", "notice", "patents") {
			reviewed[r.File] = true
			if r.Kind == "license" {
				licenses++
			}
			if !found[r.File] {
				v.fail("%s@%s: reviewed legal file %s is absent", m.Path, m.Version, r.File)
				continue
			}
			v.checkFile(r, filepath.Join(dir, r.File))
		}
		for _, name := range keys(found) {
			if !reviewed[name] {
				v.fail("%s@%s: legal file %s has not been reviewed", m.Path, m.Version, name)
			}
		}
		if licenses == 0 {
			v.fail("%s@%s: no reviewed license", m.Path, m.Version)
		}
	}

	// Legal files inside linked package directories (below the module root),
	// and nested legal files reviewed as unlinked.
	linkedDirs := map[module][]string{}
	for _, p := range pkgs {
		m := module{p.Module, p.Version}
		if !linked[m] {
			v.fail("package list names %s@%s, which no binary links", p.Module, p.Version)
			continue
		}
		rel, err := filepath.Rel(v.moduleDir(m), p.Dir)
		if err != nil || strings.HasPrefix(rel, "..") {
			v.fail("package directory %s is outside %s@%s", p.Dir, p.Module, p.Version)
			continue
		}
		linkedDirs[m] = append(linkedDirs[m], filepath.ToSlash(rel))
	}
	for _, m := range sortedModules(linked) {
		dirs := linkedDirs[m]
		nested := map[string]row{}
		for _, r := range v.rowsFor(m, "nested-linked") {
			nested[r.File] = r
		}
		seen := map[string]bool{}
		for _, rel := range dirs {
			for d := rel; d != "." && d != ""; d = filepath.ToSlash(filepath.Dir(d)) {
				entries, _ := os.ReadDir(filepath.Join(v.moduleDir(m), filepath.FromSlash(d)))
				for _, e := range entries {
					if !e.Type().IsRegular() || !legalName.MatchString(e.Name()) {
						continue
					}
					file := d + "/" + e.Name()
					if seen[file] {
						continue
					}
					seen[file] = true
					if r, ok := nested[file]; ok {
						v.checkFile(r, filepath.Join(v.moduleDir(m), filepath.FromSlash(file)))
					} else {
						v.fail("%s@%s: linked package directory holds unreviewed legal file %s", m.Path, m.Version, file)
					}
				}
			}
		}
		for _, r := range v.rowsFor(m, "nested-unlinked") {
			scope := filepath.ToSlash(filepath.Dir(r.File))
			for _, rel := range dirs {
				if rel == scope || strings.HasPrefix(rel, scope+"/") {
					v.fail("%s@%s: %s was reviewed as unlinked, but package directory %s is linked", m.Path, m.Version, r.File, rel)
				}
			}
			v.checkFile(r, filepath.Join(v.moduleDir(m), filepath.FromSlash(r.File)))
		}
	}

	// Embedded files: third-party ones must be reviewed; first-party ones are
	// recorded in the report.
	embedded := map[string]bool{}
	for _, e := range embeds {
		m := module{e.Module, e.Version}
		if !linked[m] {
			v.checked = append(v.checked, fmt.Sprintf("embedded-first-party\t%s\t%s\t-\tRECORDED", e.Module, e.File))
			continue
		}
		rel, err := filepath.Rel(v.moduleDir(m), filepath.Join(e.Dir, filepath.FromSlash(e.File)))
		if err != nil || strings.HasPrefix(rel, "..") {
			v.fail("embedded file %s is outside %s@%s", e.File, e.Module, e.Version)
			continue
		}
		rel = filepath.ToSlash(rel)
		key := m.Path + "@" + m.Version + "/" + rel
		if embedded[key] {
			continue
		}
		embedded[key] = true
		var match *row
		for _, r := range v.rowsFor(m, "embedded", "embedded-data") {
			if r.File == rel {
				r := r
				match = &r
			}
		}
		if match == nil {
			v.fail("%s@%s: embedded file %s has not been reviewed", m.Path, m.Version, rel)
			continue
		}
		v.checkFile(*match, filepath.Join(v.moduleDir(m), filepath.FromSlash(rel)))
	}
	for _, r := range v.rows {
		if (r.Kind == "embedded" || r.Kind == "embedded-data") && !embedded[r.Module+"@"+r.Version+"/"+r.File] {
			v.fail("ledger reviews embedded file %s in %s@%s, which no binary embeds (stale review)", r.File, r.Module, r.Version)
		}
	}

	// Source attribution files kept in this repository.
	attributions := 0
	for _, r := range v.rows {
		if r.Kind == "attribution" {
			attributions++
			v.checkFile(r, filepath.Join(v.o.repoRoot, filepath.FromSlash(r.File)))
		}
	}
	if attributions == 0 {
		v.fail("no reviewed source attribution")
	}
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedModules(set map[module]bool) []module {
	out := make([]module, 0, len(set))
	for m := range set {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Version < out[j].Version
	})
	return out
}

func (v *verifier) text(r row) string {
	t := strings.ReplaceAll(string(v.texts[r.Module+"@"+r.Version+"/"+r.File]), "\r\n", "\n")
	return strings.TrimRight(t, "\n") + "\n"
}

// renderNotices writes the notices deterministically. They depend only on the
// linked module sets, the reviewed files and the toolchain, not on binary
// hashes, so they change only when an obligation changes.
func (v *verifier) renderNotices(arts []artifact) []byte {
	var b strings.Builder
	targets := map[module][]string{}
	var names []string
	for _, a := range arts {
		names = append(names, a.name)
		for _, m := range a.deps {
			targets[m] = append(targets[m], a.name)
		}
	}
	sort.Strings(names)
	linked := map[module]bool{}
	for m := range targets {
		linked[m] = true
		sort.Strings(targets[m])
	}
	fmt.Fprintln(&b, "Dotway Core third-party notices")
	fmt.Fprintln(&b)
	fmt.Fprintf(&b, "Artifacts: %s\n", strings.Join(names, ", "))
	fmt.Fprintln(&b, "Generated by scripts/release/spec001-licenses from the artifacts' embedded build metadata and the reviewed")
	fmt.Fprintln(&b, "license ledger (third_party/core-licenses-reviewed.tsv). Regenerate it; do not edit it by hand.")
	fmt.Fprintln(&b, "These notices must accompany every distribution of the artifacts listed above.")
	section := func(title string) { fmt.Fprintf(&b, "\n=== %s ===\n\n", title) }
	writeFile := func(r row) { fmt.Fprintf(&b, "%s (SHA-256 %s)\n\n%s\n", r.File, r.SHA256, v.text(r)) }
	for _, r := range v.rows {
		if r.Kind != "toolchain-license" {
			continue
		}
		section(fmt.Sprintf("Go toolchain %s: standard library and runtime, linked into every artifact (%s)", r.Version, r.SPDX))
		writeFile(r)
		for _, p := range v.rows {
			if p.Kind == "toolchain-patents" && p.Version == r.Version {
				writeFile(p)
			}
		}
	}
	order := map[string]int{"license": 0, "nested-linked": 1, "notice": 2, "patents": 3}
	for _, m := range sortedModules(linked) {
		rows := v.rowsFor(m, "license", "notice", "patents", "nested-linked")
		sort.SliceStable(rows, func(i, j int) bool {
			if order[rows[i].Kind] != order[rows[j].Kind] {
				return order[rows[i].Kind] < order[rows[j].Kind]
			}
			return rows[i].File < rows[j].File
		})
		var ids []string
		for _, r := range rows {
			if (r.Kind == "license" || r.Kind == "nested-linked") && !contains(ids, r.SPDX) {
				ids = append(ids, r.SPDX)
			}
		}
		section(fmt.Sprintf("%s %s (%s)", m.Path, m.Version, strings.Join(ids, " AND ")))
		fmt.Fprintf(&b, "Linked into: %s\n\n", strings.Join(targets[m], ", "))
		for _, r := range rows {
			writeFile(r)
		}
	}
	var embedded []row
	for _, r := range v.rows {
		if r.Kind == "embedded" || r.Kind == "embedded-data" {
			embedded = append(embedded, r)
		}
	}
	if len(embedded) != 0 {
		section("Embedded third-party files")
		fmt.Fprintln(&b, "These files are compiled into the artifacts by the modules named; the terms are stated per file.")
		fmt.Fprintln(&b)
		sort.Slice(embedded, func(i, j int) bool {
			if embedded[i].Module != embedded[j].Module {
				return embedded[i].Module < embedded[j].Module
			}
			return embedded[i].File < embedded[j].File
		})
		for _, r := range embedded {
			terms := r.SPDX
			if r.Kind == "embedded-data" {
				terms = "Redistribution terms not established (open; see the T050 evidence)"
			}
			fmt.Fprintf(&b, "- %s %s: %s (SHA-256 %s). %s. %s\n", r.Module, r.Version, r.File, r.SHA256, terms, r.Note)
		}
	}
	for _, r := range v.rows {
		if r.Kind == "attribution" {
			section("Source attribution: " + r.Module + " (" + r.SPDX + ")")
			fmt.Fprintf(&b, "%s\n\n", r.Note)
			writeFile(r)
		}
	}
	return []byte(b.String())
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (v *verifier) renderReport(arts []artifact) []byte {
	var b strings.Builder
	fmt.Fprintln(&b, "# exact-artifact license verification (Spec001 T050)")
	sorted := append([]artifact(nil), arts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].name < sorted[j].name })
	for _, a := range sorted {
		fmt.Fprintf(&b, "artifact\t%s\t%s\t%s\t%d modules\n", a.name, a.target, a.sha256, len(a.deps))
	}
	lines := append([]string(nil), v.checked...)
	sort.Strings(lines)
	for _, l := range lines {
		fmt.Fprintln(&b, l)
	}
	for _, item := range v.openItems() {
		fmt.Fprintln(&b, "OPEN\t"+item)
	}
	for _, p := range v.problems {
		fmt.Fprintln(&b, "FAIL\t"+p)
	}
	return []byte(b.String())
}
