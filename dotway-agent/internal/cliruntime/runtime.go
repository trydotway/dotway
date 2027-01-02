// Package cliruntime owns the copy of the Agent that the background service
// runs when Dotway is installed through the command line.
//
// The npm directory is never registered: Windows locks a running executable,
// so npm could not update it, and an npx cache can be deleted at any time.
package cliruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// ErrBusy means another Dotway command is changing the registration.
var ErrBusy = errors.New("another Dotway command is still running")

const selfCheckTimeout = 30 * time.Second

// Store is the per-user Dotway home, normally ~/.dotway.
type Store struct{ Home string }

// Open resolves the Dotway home without creating it.
func Open() (Store, error) {
	if value := strings.TrimSpace(os.Getenv("DOTWAY_HOME")); value != "" {
		if !filepath.IsAbs(value) {
			return Store{}, errors.New("DOTWAY_HOME must be an absolute path")
		}
		if runtime.GOOS == "linux" && (inside("/tmp", value) || inside("/var/tmp", value)) {
			return Store{}, errors.New("DOTWAY_HOME must not be in /tmp: the system empties it, and the background service needs its program there")
		}
		return Store{Home: filepath.Clean(value)}, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Store{}, err
	}
	return Store{Home: filepath.Join(home, ".dotway")}, nil
}

func (s Store) runtimes() string { return filepath.Join(s.Home, "runtime") }

func binaryName() string {
	if runtime.GOOS == "windows" {
		return "dotway-agent.exe"
	}
	return "dotway-agent"
}

// Owns reports whether path is a binary this store installed, including the
// ~/.dotway/bin location used by the first npm releases.
func (s Store) Owns(path string) bool {
	for _, root := range []string{s.runtimes(), filepath.Join(s.Home, "bin")} {
		if inside(root, path) {
			return true
		}
	}
	return false
}

func inside(root, path string) bool {
	root, path = filepath.Clean(root), filepath.Clean(path)
	if runtime.GOOS == "windows" {
		root, path = strings.ToLower(root), strings.ToLower(path)
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Path is where a binary with this version and checksum belongs.
func (s Store) Path(version, checksum string) string {
	return filepath.Join(s.runtimes(), version+"-"+checksum[:12], binaryName())
}

// Current returns the runtime path for the running executable, without
// writing anything.
func (s Store) Current(version string) (path string, err error) {
	source, checksum, err := self()
	if err != nil {
		return "", err
	}
	if s.Owns(source) {
		return source, nil
	}
	return s.Path(version, checksum), nil
}

// Install copies the running executable into the store and proves that the
// copy starts. An identical, already installed copy is reused.
func (s Store) Install(ctx context.Context, version string) (string, error) {
	source, checksum, err := self()
	if err != nil {
		return "", err
	}
	if s.Owns(source) {
		return source, nil
	}
	return s.installFrom(ctx, source, checksum, version)
}

func (s Store) installFrom(ctx context.Context, source, checksum, version string) (string, error) {
	target := s.Path(version, checksum)
	if existing, err := fileChecksum(target); err == nil && existing == checksum {
		return target, nil
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	temp, err := copyFile(source, dir, checksum)
	if err != nil {
		return "", err
	}
	defer os.Remove(temp)
	if err = selfCheck(ctx, temp, version); err != nil {
		return "", err
	}
	if err = os.Rename(temp, target); err != nil {
		return "", fmt.Errorf("install the Dotway runtime: %w", err)
	}
	return target, nil
}

func self() (path, checksum string, err error) {
	if path, err = os.Executable(); err != nil {
		return "", "", err
	}
	if resolved, resolveErr := filepath.EvalSymlinks(path); resolveErr == nil {
		path = resolved
	}
	checksum, err = fileChecksum(path)
	return path, checksum, err
}

func fileChecksum(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("the Dotway runtime is not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	hash := sha256.New()
	if _, err = io.Copy(hash, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func copyFile(source, dir, checksum string) (string, error) {
	in, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer in.Close()
	pattern := ".dotway-agent-*"
	if runtime.GOOS == "windows" {
		pattern += ".exe" // Windows only starts a file with this extension.
	}
	out, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, hash), in)
	if err == nil {
		err = out.Chmod(0o755)
	}
	if runtime.GOOS == "windows" && err != nil && errors.Is(err, errors.ErrUnsupported) {
		err = nil
	}
	if err == nil {
		err = out.Sync()
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err == nil && hex.EncodeToString(hash.Sum(nil)) != checksum {
		err = errors.New("the Dotway runtime changed while it was being copied")
	}
	if err != nil {
		_ = os.Remove(out.Name())
		return "", err
	}
	return out.Name(), nil
}

func selfCheck(parent context.Context, path, version string) error {
	ctx, cancel := context.WithTimeout(parent, selfCheckTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, path, "version")
	configureHidden(command)
	raw, err := command.Output()
	if ctx.Err() != nil && parent.Err() == nil {
		return errors.New("the installed Dotway runtime did not answer")
	}
	if err != nil {
		return fmt.Errorf("the installed Dotway runtime cannot start from %s: %w", filepath.Dir(path), err)
	}
	if fields := strings.Fields(string(raw)); len(fields) != 2 || fields[1] != version {
		return errors.New("the installed Dotway runtime reports another version")
	}
	return nil
}

// Prune removes every runtime except the given binaries. A file that is still
// in use stays and is retried next time.
func (s Store) Prune(keep ...string) {
	kept := map[string]bool{}
	for _, path := range keep {
		if path != "" {
			kept[normalize(filepath.Dir(path))] = true
		}
	}
	entries, err := os.ReadDir(s.runtimes())
	if err != nil {
		return
	}
	for _, entry := range entries {
		dir := filepath.Join(s.runtimes(), entry.Name())
		if entry.IsDir() && !kept[normalize(dir)] {
			_ = os.RemoveAll(dir)
		}
	}
}

func normalize(path string) string {
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

// Installed lists runtime binaries, newest first.
func (s Store) Installed() []string {
	matches, _ := filepath.Glob(filepath.Join(s.runtimes(), "*", binaryName()))
	modified := func(path string) time.Time {
		if info, err := os.Stat(path); err == nil {
			return info.ModTime()
		}
		return time.Time{}
	}
	sort.SliceStable(matches, func(i, j int) bool { return modified(matches[i]).After(modified(matches[j])) })
	return matches
}

// Remove deletes every runtime and the first npm release's binary. Identity,
// configuration and logs live elsewhere and are not touched.
func (s Store) Remove() error {
	var errs []error
	errs = append(errs, os.RemoveAll(s.runtimes()), os.RemoveAll(filepath.Join(s.Home, "browser")))
	for _, legacy := range []string{filepath.Join(s.Home, "bin", binaryName()), filepath.Join(s.Home, "install.json")} {
		if err := os.Remove(legacy); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	_ = os.Remove(filepath.Join(s.Home, "bin")) // only when empty
	return errors.Join(errs...)
}

// Lock serializes commands that change the registration. The operating system
// releases it when the holder exits, so a crash never leaves it behind.
func (s Store) Lock(ctx context.Context, wait time.Duration) (func(), error) {
	if err := os.MkdirAll(s.Home, 0o700); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		release, err := tryLock(filepath.Join(s.Home, "cli.lock"))
		if err == nil || !errors.Is(err, ErrBusy) {
			return release, err
		}
		if time.Now().After(deadline) {
			return nil, ErrBusy
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
