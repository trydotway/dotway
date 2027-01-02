// Command spec013-npm builds the npm packages of the Dotway command line:
// one package with a native program per platform and the "dotway" package that
// selects among them. It never contacts npm and never publishes.
//
//	go run scripts/release/spec013-npm/main.go -version 2.0.0-rc.12 -out /absolute/new/directory
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

// target uses the names Node.js reports, because npm selects by them.
type target struct{ os, cpu, goos, goarch, label string }

var targets = []target{
	{"linux", "x64", "linux", "amd64", "Linux x64"},
	{"linux", "arm64", "linux", "arm64", "Linux arm64"},
	{"darwin", "x64", "darwin", "amd64", "macOS x64"},
	{"darwin", "arm64", "darwin", "arm64", "macOS arm64"},
	{"win32", "x64", "windows", "amd64", "Windows x64"},
	{"win32", "arm64", "windows", "arm64", "Windows arm64"},
}

func (t target) name() string { return "@trydotway/cli-" + t.os + "-" + t.cpu }

func (t target) binary() string {
	if t.goos == "windows" {
		return "dotway.exe"
	}
	return "dotway"
}

var versionPattern = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-rc\.[1-9]\d*)?$`)

func main() {
	log.SetFlags(0)
	version := flag.String("version", "", "release version, MAJOR.MINOR.PATCH or MAJOR.MINOR.PATCH-rc.N")
	out := flag.String("out", "", "absolute path of a directory that does not exist yet")
	var qa acceptance
	flag.BoolVar(&qa.enabled, "qa", false, "local acceptance build: accepts uncommitted changes and can never be published")
	flag.StringVar(&qa.flags, "qa-ldflags", "", "extra linker flags for -qa")
	flag.StringVar(&qa.overlay, "qa-overlay", "", "go build -overlay file for -qa")
	flag.StringVar(&qa.only, "qa-only", "", "build one platform for -qa, for example win32-x64")
	flag.Parse()
	if err := build(*version, *out, qa); err != nil {
		log.Fatal(err)
	}
}

// acceptance changes a build for scripts/qa/cli-npm-acceptance.mjs. Its
// packages are marked private, which makes npm refuse to publish them.
type acceptance struct {
	enabled              bool
	flags, overlay, only string
}

func build(version, out string, qa acceptance) error {
	if !versionPattern.MatchString(version) {
		return errors.New("-version must be MAJOR.MINOR.PATCH or MAJOR.MINOR.PATCH-rc.N")
	}
	if !filepath.IsAbs(out) {
		return errors.New("-out must be an absolute path")
	}
	if !qa.enabled && qa != (acceptance{}) {
		return errors.New("the -qa-… flags need -qa")
	}
	root, err := output("", nil, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	revision, err := output(root, nil, "git", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	dirty, err := output(root, nil, "git", "status", "--porcelain")
	if err != nil {
		return err
	}
	if dirty != "" && !qa.enabled {
		return errors.New("commit all changes first, so the release has an exact source revision")
	}
	if err = os.Mkdir(out, 0o755); err != nil {
		return err
	}
	cache, err := output(filepath.Join(root, "dotway-agent"), nil, "go", "env", "GOMODCACHE")
	if err != nil {
		return err
	}
	builtAt, err := output(root, []string{"TZ=UTC"}, "git", "show", "-s", "--format=%cd", "--date=format-local:%Y-%m-%dT%H:%M:%SZ", "HEAD")
	if err != nil {
		return err
	}
	if _, err = time.Parse(time.RFC3339, builtAt); err != nil {
		return err
	}
	if dirty != "" {
		revision = ""
	}

	source := filepath.Join(root, "bootstrap", "npm")
	license, err := os.ReadFile(filepath.Join(source, "LICENSE"))
	if err != nil {
		return err
	}
	var folders []string
	optional := map[string]string{}
	for _, t := range targets {
		if qa.only != "" && qa.only != t.os+"-"+t.cpu {
			continue
		}
		dir := filepath.Join(out, "packages", "cli-"+t.os+"-"+t.cpu)
		if err = buildPlatform(root, dir, cache, t, version, revision, builtAt, qa, license); err != nil {
			return fmt.Errorf("%s: %w", t.label, err)
		}
		folders = append(folders, dir)
		optional[t.name()] = version
	}
	main := filepath.Join(out, "packages", "dotway")
	if err = buildMain(source, main, version, optional, qa); err != nil {
		return err
	}
	// The platform packages come first: publishing "dotway" before them would
	// give early users a command without a program.
	folders = append(folders, main)
	return pack(out, folders, version, revision)
}

func buildPlatform(root, dir, cache string, t target, version, revision, builtAt string, qa acceptance, license []byte) error {
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		return err
	}
	binary := filepath.Join(dir, "bin", t.binary())
	const info = "dotway.dev/agent/internal/buildinfo."
	flags := "-s -w -X " + info + "Version=" + version + " -X " + info + "Revision=" + revision + " -X " + info + "BuiltAt=" + builtAt
	if qa.flags != "" {
		flags += " " + qa.flags
	}
	arguments := []string{"build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-ldflags", flags}
	if qa.overlay != "" {
		arguments = append(arguments, "-overlay", qa.overlay)
	}
	environment := []string{"GOOS=" + t.goos, "GOARCH=" + t.goarch, "CGO_ENABLED=0", "GOENV=off", "GOWORK=off", "GOFLAGS=", "GOEXPERIMENT=", "GOAMD64=v1", "GOARM64=v8.0", "GOTOOLCHAIN=auto"}
	if _, err := output(filepath.Join(root, "dotway-agent"), environment, "go", append(arguments, "-o", binary, "./cmd/dotway-agent")...); err != nil {
		return err
	}
	if t.goos == runtime.GOOS && t.goarch == runtime.GOARCH {
		said, err := output("", nil, binary, "version")
		if err != nil || said != "dotway "+version {
			return fmt.Errorf("the program reports %q: %v", said, err)
		}
	}
	notices, err := output(root, nil, "go", "run", "scripts/release/spec001-notices/main.go", "-module-cache", cache, "-source-notices", filepath.Join(root, "third_party"), binary)
	if err != nil {
		return err
	}
	readme := "# " + t.name() + "\n\nThe Dotway program for " + t.label + ". It is installed by [`dotway`](https://www.npmjs.com/package/dotway). Install that package instead:\n\n```sh\nnpm install -g dotway\n```\n"
	for name, content := range map[string][]byte{"LICENSE": license, "THIRD_PARTY_NOTICES.txt": []byte(notices + "\n"), "README.md": []byte(readme)} {
		if err = os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
			return err
		}
	}
	manifest := map[string]any{
		"name": t.name(), "version": version, "description": "The Dotway program for " + t.label,
		"license": "Apache-2.0", "homepage": "https://trydotway.com/",
		"author": map[string]string{"name": "Dotway", "url": "https://trydotway.com"},
		"os":     []string{t.os}, "cpu": []string{t.cpu}, "preferUnplugged": true,
		"files":         []string{"bin/", "LICENSE", "THIRD_PARTY_NOTICES.txt", "README.md"},
		"publishConfig": map[string]string{"access": "public"},
	}
	if qa.enabled {
		manifest["private"] = true
	}
	return writeJSON(filepath.Join(dir, "package.json"), manifest)
}

func buildMain(source, dir, version string, optional map[string]string, qa acceptance) error {
	raw, err := os.ReadFile(filepath.Join(source, "package.json"))
	if err != nil {
		return err
	}
	var manifest map[string]any
	if err = json.Unmarshal(raw, &manifest); err != nil {
		return err
	}
	for _, field := range []string{"dependencies", "optionalDependencies"} {
		if _, exists := manifest[field]; exists {
			return fmt.Errorf("bootstrap/npm/package.json must not set %s", field)
		}
	}
	manifest["version"], manifest["optionalDependencies"] = version, optional
	if qa.enabled {
		manifest["private"] = true
	}
	delete(manifest, "scripts") // tests stay in the source; nothing runs on install
	if err = os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, name := range []string{"bin/dotway.js", "lib/launcher.js", "lib/text.js", "README.md", "LICENSE"} {
		content, err := os.ReadFile(filepath.Join(source, filepath.FromSlash(name)))
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if strings.HasPrefix(name, "bin/") {
			mode = 0o755
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		if err = os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err = os.WriteFile(target, content, mode); err != nil {
			return err
		}
	}
	return writeJSON(filepath.Join(dir, "package.json"), manifest)
}

// allowed is every file a package may hold; anything else stops the release.
func allowed(name string) bool {
	return slices.Contains([]string{"package.json", "README.md", "LICENSE", "THIRD_PARTY_NOTICES.txt",
		"bin/dotway", "bin/dotway.exe", "bin/dotway.js", "lib/launcher.js", "lib/text.js"}, name)
}

func pack(out string, folders []string, version, revision string) error {
	tarballs := filepath.Join(out, "tarballs")
	if err := os.Mkdir(tarballs, 0o755); err != nil {
		return err
	}
	type entry struct {
		Name      string `json:"name"`
		File      string `json:"file"`
		SHA256    string `json:"sha256"`
		Integrity string `json:"integrity"`
		Size      int64  `json:"size"`
	}
	var entries []entry
	for _, folder := range folders {
		raw, err := output(folder, nil, "npm", "pack", "--json", "--ignore-scripts", "--pack-destination", tarballs)
		if err != nil {
			return err
		}
		var packed []struct {
			Name, Version, Filename, Integrity string
			Files                              []struct{ Path string }
		}
		if err = json.Unmarshal([]byte(raw), &packed); err != nil || len(packed) != 1 || packed[0].Version != version {
			return fmt.Errorf("unexpected npm pack result for %s", folder)
		}
		for _, file := range packed[0].Files {
			if !allowed(file.Path) {
				return fmt.Errorf("%s would publish %s", packed[0].Name, file.Path)
			}
		}
		path := filepath.Join(tarballs, packed[0].Filename)
		sum, size, err := checksum(path)
		if err != nil {
			return err
		}
		entries = append(entries, entry{packed[0].Name, packed[0].Filename, sum, packed[0].Integrity, size})
		fmt.Printf("%-32s %6.1f MB  %s\n", packed[0].Name, float64(size)/1e6, sum)
	}
	// This is local pack evidence, not publication or approval. The release
	// publisher must independently compare the registry digests for every platform.
	platformIntegrity := map[string]string{}
	for _, e := range entries {
		for suffix, alias := range map[string]string{"win32-x64": "windows-x64", "win32-arm64": "windows-arm64", "darwin-x64": "macos-x64", "darwin-arm64": "macos-arm64", "linux-x64": "linux-x64", "linux-arm64": "linux-arm64"} {
			if e.Name == "@trydotway/cli-"+suffix {
				platformIntegrity[alias] = e.Integrity
			}
		}
	}
	return writeJSON(filepath.Join(out, "release.json"), map[string]any{
		"schema": 1, "version": version, "source_revision": revision, "publish_order": entries, "platform_integrity": platformIntegrity,
	})
}

func checksum(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, f)
	return fmt.Sprintf("%x", hash.Sum(nil)), size, err
}

func writeJSON(path string, value any) error {
	var raw bytes.Buffer
	encoder := json.NewEncoder(&raw)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return err
	}
	return os.WriteFile(path, raw.Bytes(), 0o644)
}

func output(dir string, environment []string, name string, args ...string) (string, error) {
	command := exec.Command(name, args...)
	command.Dir, command.Env = dir, append(os.Environ(), environment...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	raw, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args[:min(2, len(args))], " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(raw)), nil
}
