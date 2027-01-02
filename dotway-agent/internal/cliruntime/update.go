package cliruntime

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// maxPackage is far above the size of a real package (about 12 MB packed).
const maxPackage = 200 << 20

func (s Store) commandDir() string { return filepath.Join(s.Home, "cli") }

// Command returns the "dotway" program when install.sh or install.ps1 put this
// one here, and "" otherwise. That program updates itself; npm updates its own.
func (s Store) Command() string {
	path, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	home, err := filepath.EvalSymlinks(s.commandDir())
	if err != nil || !inside(home, path) {
		return ""
	}
	return filepath.Join(s.commandDir(), commandName())
}

func commandName() string {
	if runtime.GOOS == "windows" {
		return "dotway.exe"
	}
	return "dotway"
}

// PackageName is the npm package with the program for this computer.
func PackageName() string { return packageName() }

func packageName() string {
	system, cpu := runtime.GOOS, runtime.GOARCH
	if system == "windows" {
		system = "win32"
	}
	if cpu == "amd64" {
		cpu = "x64"
	}
	return "cli-" + system + "-" + cpu
}

// CommandUpdate is an installed new version of the "dotway" command. The former
// one waits until the new one has shown that it works here.
type CommandUpdate struct {
	Program string
	former  string
}

// Keep removes the former version. Windows keeps the file while it runs; the
// next update removes it.
func (u CommandUpdate) Keep() { _ = os.Remove(u.former) }

// Restore puts the former version back.
func (u CommandUpdate) Restore() error {
	return replaceProgram(u.former, u.Program, u.former+".failed.exe")
}

// UpdateCommand replaces the installed "dotway" with another published version.
// The npm registry gives the address and the SHA-512; a package that does not
// match or does not start changes nothing.
func (s Store) UpdateCommand(ctx context.Context, registry, version string) (update CommandUpdate, err error) {
	folder := s.commandDir()
	if err = os.MkdirAll(folder, 0o755); err != nil {
		return update, err
	}
	work, err := os.MkdirTemp(folder, ".update-")
	if err != nil {
		return update, err
	}
	defer os.RemoveAll(work)
	program, err := StagePackage(ctx, registry, version, "", work)
	if err != nil {
		return update, err
	}
	return s.replaceCommand(program)
}

// StagePackage downloads a published version for this computer into dir and
// proves that it starts. It changes nothing that is installed. With integrity
// the registry must also name exactly that SHA-512.
func StagePackage(ctx context.Context, registry, version, integrity, dir string) (program string, err error) {
	name := packageName()
	raw, err := fetch(ctx, registry+"/@trydotway%2f"+name+"/"+version)
	if err != nil {
		return "", err
	}
	defer raw.Close()
	var about struct {
		Dist struct{ Tarball, Integrity string }
	}
	if err = json.NewDecoder(io.LimitReader(raw, 1<<20)).Decode(&about); err != nil {
		return "", errors.New("the npm registry gave no address for this version")
	}
	if integrity != "" && about.Dist.Integrity != integrity {
		return "", ErrIntegrity
	}
	wanted, isSHA512 := strings.CutPrefix(about.Dist.Integrity, "sha512-")
	if !strings.HasPrefix(about.Dist.Tarball, registry+"/@trydotway/"+name+"/-/") || !isSHA512 {
		return "", errors.New("the download address is not valid")
	}
	archive := filepath.Join(dir, "package.tgz")
	if err = download(ctx, about.Dist.Tarball, archive, wanted); err != nil {
		return "", err
	}
	defer os.Remove(archive)
	if err = unpack(archive, dir); err != nil {
		return "", err
	}
	program = filepath.Join(dir, commandName())
	return program, selfCheck(ctx, program, version)
}

// ErrIntegrity: the package is not the one that was announced.
var ErrIntegrity = errors.New("the published package differs from the announced release")

// ReplaceCommand puts a staged program in the place of the installed "dotway"
// command. installed is false where install.sh or install.ps1 put none here:
// npm and the App keep their own file, and only the background Agent changes.
func (s Store) ReplaceCommand(program string) (update CommandUpdate, installed bool, err error) {
	info, err := os.Lstat(filepath.Join(s.commandDir(), commandName()))
	if err != nil || !info.Mode().IsRegular() {
		return update, false, nil
	}
	update, err = s.replaceCommand(program)
	return update, err == nil, err
}

func (s Store) replaceCommand(program string) (CommandUpdate, error) {
	folder, staged := s.commandDir(), filepath.Dir(program)
	former, _ := filepath.Glob(filepath.Join(folder, "dotway.old-*.exe"))
	for _, path := range former {
		_ = os.Remove(path) // fails on Windows while that one still runs
	}
	mark := make([]byte, 6)
	if _, err := rand.Read(mark); err != nil {
		return CommandUpdate{}, err
	}
	update := CommandUpdate{Program: filepath.Join(folder, commandName()),
		former: filepath.Join(folder, "dotway.old-"+hex.EncodeToString(mark)+".exe")}
	if err := replaceProgram(program, update.Program, update.former); err != nil {
		return update, fmt.Errorf("install the new version: %w", err)
	}
	for _, name := range []string{"LICENSE", "THIRD_PARTY_NOTICES.txt"} {
		_ = os.Rename(filepath.Join(staged, name), filepath.Join(folder, name))
	}
	return update, nil
}

// LockUpdate is held by the one process that installs an online update. The
// operating system releases it when that process ends, however it ends.
func (s Store) LockUpdate() (func(), error) {
	if err := os.MkdirAll(s.Home, 0o700); err != nil {
		return nil, err
	}
	return tryLock(filepath.Join(s.Home, "update.lock"))
}

// Hidden keeps a program that a background process starts from opening a window.
func Hidden(command *exec.Cmd) { configureHidden(command) }

func fetch(ctx context.Context, address string) (io.ReadCloser, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("the npm registry could not be reached")
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("the npm registry answered %d", response.StatusCode)
	}
	return response.Body, nil
}

func download(ctx context.Context, address, path, wanted string) error {
	body, err := fetch(ctx, address)
	if err != nil {
		return err
	}
	defer body.Close()
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	sum := sha512.New()
	_, err = io.Copy(io.MultiWriter(out, sum), io.LimitReader(body, maxPackage))
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("the download did not finish")
	}
	if base64.StdEncoding.EncodeToString(sum.Sum(nil)) != wanted {
		return errors.New("the download is damaged")
	}
	return nil
}

// unpack writes the program and its notices; nothing else in the archive can
// choose a path.
func unpack(archive, dir string) error {
	in, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer in.Close()
	plain, err := gzip.NewReader(in)
	if err != nil {
		return errors.New("the download could not be opened")
	}
	type file struct {
		name string
		mode os.FileMode
	}
	wanted := map[string]file{
		"package/bin/" + commandName():    {commandName(), 0o755},
		"package/LICENSE":                 {"LICENSE", 0o644},
		"package/THIRD_PARTY_NOTICES.txt": {"THIRD_PARTY_NOTICES.txt", 0o644},
	}
	found := false
	for files := tar.NewReader(plain); ; {
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.New("the download could not be opened")
		}
		target, ok := wanted[header.Name]
		if !ok || header.Typeflag != tar.TypeReg {
			continue
		}
		out, err := os.OpenFile(filepath.Join(dir, target.name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, target.mode)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, io.LimitReader(files, maxPackage))
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		found = found || target.name == commandName()
	}
	if !found {
		return errors.New("the download has no program for this computer")
	}
	return nil
}

// replaceProgram puts program in the place of target, which may be running, and
// keeps the file that was there as former.
func replaceProgram(program, target, former string) error {
	if runtime.GOOS != "windows" {
		// A second name for the old file, so "dotway" never disappears.
		if err := os.Link(target, former); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return os.Rename(program, target)
	}
	// Windows can rename a running program, but not overwrite it.
	moved := os.Rename(target, former)
	if moved != nil && !errors.Is(moved, os.ErrNotExist) {
		return moved
	}
	if err := os.Rename(program, target); err != nil {
		if moved == nil {
			_ = os.Rename(former, target)
		}
		return err
	}
	return nil
}
