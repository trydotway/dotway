package main

import (
	"crypto/sha256"
	"debug/buildinfo"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

type dependency struct {
	name    string
	version string
}

type notice struct {
	name    string
	content []byte
}

func main() {
	cache := flag.String("module-cache", "", "verified Go module cache directory")
	sourceNotices := flag.String("source-notices", "", "first-party source notice directory to include")
	flag.Parse()
	if err := writeNotices(os.Stdout, *cache, *sourceNotices, flag.Args()); err != nil {
		log.Fatal(err)
	}
}

func writeNotices(out io.Writer, cache, sourceNotices string, binaries []string) error {
	if !filepath.IsAbs(cache) || len(binaries) == 0 {
		return fmt.Errorf("provide an absolute -module-cache path and at least one Go binary")
	}
	deps := map[dependency]bool{}
	var buildNames []string
	for _, binary := range binaries {
		info, err := buildinfo.ReadFile(binary)
		if err != nil {
			return fmt.Errorf("read Go build metadata for %s: %w", filepath.Base(binary), err)
		}
		buildNames = append(buildNames, filepath.Base(binary))
		deps[dependency{name: "Go standard library", version: info.GoVersion}] = true
		for _, m := range info.Deps {
			if m.Replace != nil || m.Sum == "" {
				return fmt.Errorf("unverified linked module %s in %s", m.Path, filepath.Base(binary))
			}
			deps[dependency{name: m.Path, version: m.Version}] = true
		}
	}

	ordered := make([]dependency, 0, len(deps))
	for dep := range deps {
		ordered = append(ordered, dep)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].name == ordered[j].name {
			return ordered[i].version < ordered[j].version
		}
		return ordered[i].name < ordered[j].name
	})

	var result strings.Builder
	result.WriteString("Dotway engineering third-party notices\n\n")
	sort.Strings(buildNames)
	fmt.Fprintf(&result, "Go artifacts: %s\n", strings.Join(buildNames, ", "))
	for _, dep := range ordered {
		dir, err := dependencyDirectory(cache, dep)
		if err != nil {
			return err
		}
		notices, err := readNotices(dir)
		if err != nil {
			return fmt.Errorf("%s %s: %w", dep.name, dep.version, err)
		}
		writeSection(&result, dep.name+" "+dep.version, notices)
	}
	if sourceNotices != "" {
		notices, err := readNotices(sourceNotices)
		if err != nil {
			return fmt.Errorf("source notices: %w", err)
		}
		writeSection(&result, "Source notices", notices)
	}
	_, err := io.WriteString(out, result.String())
	return err
}

func writeSection(result *strings.Builder, name string, notices []notice) {
	fmt.Fprintf(result, "\n=== %s ===\n", name)
	for _, file := range notices {
		fmt.Fprintf(result, "\n%s (SHA-256 %x)\n\n", file.name, sha256.Sum256(file.content))
		result.Write(file.content)
		if file.content[len(file.content)-1] != '\n' {
			result.WriteByte('\n')
		}
	}
}

func dependencyDirectory(cache string, dep dependency) (string, error) {
	name, version := dep.name, dep.version
	if name == "Go standard library" {
		if !strings.HasPrefix(version, "go1.") {
			return "", fmt.Errorf("unsupported Go toolchain version %q", version)
		}
		name = "golang.org/toolchain"
		version = fmt.Sprintf("v0.0.1-%s.%s-%s", version, runtime.GOOS, runtime.GOARCH)
	}
	if !filepath.IsLocal(name) || !filepath.IsLocal(version) || version == "." ||
		strings.ContainsAny(name, "\\!@\r\n") || strings.ContainsAny(version, "/\\!@\r\n") {
		return "", fmt.Errorf("invalid module cache path for %s %s", dep.name, dep.version)
	}
	var escaped strings.Builder
	for _, r := range name + "@" + version {
		if r >= 'A' && r <= 'Z' {
			escaped.WriteByte('!')
			r += 'a' - 'A'
		}
		escaped.WriteRune(r)
	}
	return filepath.Join(cache, filepath.FromSlash(escaped.String())), nil
}

func readNotices(dir string) ([]notice, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var notices []notice
	for _, entry := range entries {
		name := entry.Name()
		prefix := strings.ToUpper(name)
		if !entry.Type().IsRegular() ||
			!(strings.HasPrefix(prefix, "LICENSE") || strings.HasPrefix(prefix, "LICENCE") ||
				strings.HasPrefix(prefix, "COPYING") || strings.HasPrefix(prefix, "NOTICE") ||
				strings.HasSuffix(prefix, "-LICENSE") || prefix == "PATENTS") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			return nil, fmt.Errorf("empty notice file %s", name)
		}
		notices = append(notices, notice{name: name, content: raw})
	}
	if len(notices) == 0 {
		return nil, fmt.Errorf("no license or notice file found")
	}
	return notices, nil
}
