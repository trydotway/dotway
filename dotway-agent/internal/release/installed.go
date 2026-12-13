package release

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"sync"
	"time"
)

// Build is the metadata of one component build. Every field is optional:
// a development build has only a version.
type Build struct {
	Version  string `json:"version,omitempty"`
	Number   string `json:"build_number,omitempty"`
	Revision string `json:"revision,omitempty"`
	BuiltAt  string `json:"built_at,omitempty"`
}

// Installed describes the package installed next to the running GoCore.
// Desktop is set only when the Desktop binary on disk matches the installed
// manifest byte for byte (SHA-256), so a replaced or partial Desktop is
// reported as unknown rather than guessed.
type Installed struct {
	Package Build  `json:"package"`
	Channel string `json:"channel,omitempty"`
	Desktop *Build `json:"desktop,omitempty"`
}

type payloadFile struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// payloadManifest is the installer's payload.json (schema 2). Build fields
// were added for 2.0.0; legacy QA manifests omit them.
type payloadManifest struct {
	Schema      int           `json:"schema"`
	Version     string        `json:"version"`
	Revision    string        `json:"revision"`
	BuildNumber uint64        `json:"build_number,omitempty"`
	Channel     string        `json:"channel,omitempty"`
	BuiltAt     string        `json:"built_at,omitempty"`
	Files       []payloadFile `json:"files"`
}

const (
	maxManifestBytes = 16 << 10
	maxDesktopBytes  = 512 << 20
)

var (
	revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256Pattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	builtAtPattern  = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}(Z|[+-][0-9]{2}:[0-9]{2})$`)
	// ErrNotInstalled means no verified package manifest is next to the GoCore.
	ErrNotInstalled = errors.New("no installed Dotway package manifest")
)

// DesktopBinaryName is the Desktop executable installed beside the GoCore.
func DesktopBinaryName(goos string) string {
	if goos == "windows" {
		return "dotway.exe"
	}
	return "dotway"
}

func AgentBinaryName(goos string) string {
	if goos == "windows" {
		return "dotway-agent.exe"
	}
	return "dotway-agent"
}

// ReadInstalled reads payload.json in dir and verifies that the running
// GoCore package identity is still represented by the installed Agent bytes.
// Desktop is reported only when its own bytes also match the manifest.
func ReadInstalled(dir, goos string) (Installed, error) {
	var out Installed
	raw, err := readBounded(filepath.Join(dir, "payload.json"), maxManifestBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, ErrNotInstalled
		}
		return out, err
	}
	var m payloadManifest
	if json.Unmarshal(raw, &m) != nil || m.Schema != 2 || !revisionPattern.MatchString(m.Revision) {
		return out, errors.New("invalid installed Dotway package manifest")
	}
	version, err := Parse(m.Version)
	if err != nil {
		return out, errors.New("invalid installed Dotway package version")
	}
	out.Package = Build{Version: m.Version, Revision: m.Revision}
	if m.BuildNumber > 0 {
		out.Package.Number = strconv.FormatUint(m.BuildNumber, 10)
	}
	if builtAtPattern.MatchString(m.BuiltAt) {
		out.Package.BuiltAt = m.BuiltAt
	}
	out.Channel = version.Channel()
	agentName := AgentBinaryName(goos)
	desktopName := DesktopBinaryName(goos)
	agentVerified := false
	for _, file := range m.Files {
		if file.Name != agentName && file.Name != desktopName {
			continue
		}
		if file.Bytes <= 0 || file.Bytes > maxDesktopBytes || !sha256Pattern.MatchString(file.SHA256) {
			if file.Name == agentName {
				return Installed{}, errors.New("installed GoCore manifest entry is invalid")
			}
			continue
		}
		sum, size, hashErr := fileSHA256(filepath.Join(dir, file.Name))
		verified := hashErr == nil && size == file.Bytes && sum == file.SHA256
		if file.Name == agentName {
			agentVerified = verified
			continue
		}
		if verified {
			desktop := out.Package
			out.Desktop = &desktop
		}
	}
	if !agentVerified {
		return Installed{}, errors.New("installed GoCore does not match its package manifest")
	}
	return out, nil
}

func readBounded(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("installed manifest is not a bounded regular file")
	}
	return io.ReadAll(io.LimitReader(file, limit+1))
}

func fileSHA256(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxDesktopBytes {
		return "", 0, errors.New("not a bounded regular file")
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(file, maxDesktopBytes+1))
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), n, nil
}

// Detector caches ReadInstalled for the directory of the running GoCore and
// re-reads only when the manifest or the Desktop binary changes, so the
// Desktop hash is not recomputed on every heartbeat.
type Detector struct {
	mu     sync.Mutex
	dir    string
	goos   string
	key    string
	value  Installed
	err    error
	loaded bool
}

// NewDetector watches the directory of the given executable path.
func NewDetector(executable string) *Detector {
	return &Detector{dir: filepath.Dir(executable), goos: runtime.GOOS}
}

func stamp(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return "-"
	}
	return strconv.FormatInt(info.Size(), 10) + "@" + info.ModTime().UTC().Format(time.RFC3339Nano)
}

// Current returns the verified installed package, or ErrNotInstalled.
func (d *Detector) Current() (Installed, error) {
	if d == nil || d.dir == "" {
		return Installed{}, ErrNotInstalled
	}
	key := stamp(filepath.Join(d.dir, "payload.json")) + "|" +
		stamp(filepath.Join(d.dir, AgentBinaryName(d.goos))) + "|" +
		stamp(filepath.Join(d.dir, DesktopBinaryName(d.goos)))
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.loaded || key != d.key {
		d.value, d.err = ReadInstalled(d.dir, d.goos)
		d.key, d.loaded = key, true
	}
	return d.value, d.err
}
