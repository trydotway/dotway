package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	Name        = "dotway-agent"
	DisplayName = "Dotway Agent"
)

// Output and Errors receive what the operating system's service tool prints.
// The interactive CLI redirects both so they cannot corrupt its own output.
var (
	Output io.Writer = os.Stdout
	Errors io.Writer = os.Stderr
)

type Config struct {
	BinaryPath string
	StateDir   string
	ServerURL  string
}

type Status struct {
	Installed bool   `json:"installed"`
	Enabled   bool   `json:"enabled"`
	Running   bool   `json:"running"`
	Manager   string `json:"manager"`
	Detail    string `json:"detail,omitempty"`
}

// AgentProcess is an Agent that works with a state folder.
type AgentProcess struct {
	PID        int  `json:"pid,omitempty"`
	Background bool `json:"background"` // false for one in a terminal
}

func (c Config) Validate() error {
	if !filepath.IsAbs(c.BinaryPath) || !filepath.IsAbs(c.StateDir) {
		return errors.New("Dotway service paths must be absolute")
	}
	if strings.TrimSpace(c.ServerURL) == "" {
		return errors.New("Dotway Gateway origin is required")
	}
	return nil
}

func (c Config) ServiceArgs() []string {
	return []string{"service-run", "--state-dir", c.StateDir, "--server", c.ServerURL}
}

func composeServiceBinaryPath(c Config, escapeArg func(string) string) string {
	parts := append([]string{c.BinaryPath}, c.ServiceArgs()...)
	var command strings.Builder
	for i, part := range parts {
		if i > 0 {
			command.WriteByte(' ')
		}
		command.WriteString(escapeArg(part))
	}
	return command.String()
}

// Outdated says that the registration has to be written again although it names
// the right program: an earlier version wrote it, or a setting changed.
func Outdated(c Config) bool { return c.Validate() == nil && outdated(c) }

// RunManaged is the life of a background Agent. On Windows and Linux only one
// works with a state folder: there one can also run in a terminal. launchd sees
// to that by itself.
func RunManaged(stateDir string, run func(context.Context) error) error {
	return runManaged(stateDir, run)
}

// RunGuard waits for the Agent named in args and starts it again unless it ended
// on purpose. Only Windows needs it, and only the Agent starts it.
func RunGuard(args []string) error {
	return runGuard(args)
}

func PreflightInstall() error {
	return preflightInstall()
}

func Install(c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	return install(c)
}

func Start() error {
	return start()
}

func Stop() error {
	err := stop()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func Restart() error {
	if err := stop(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return start()
}

func Uninstall() error {
	return uninstall()
}

// Available reports whether this session can manage a background Agent at all.
func Available() error { return available() }

func CurrentStatus() (Status, error) {
	return status()
}

// writeIfChanged leaves a file alone that already says the same.
func writeIfChanged(filename string, content []byte, mode os.FileMode) (changed bool, err error) {
	if info, statErr := os.Lstat(filename); statErr == nil && info.Mode().IsRegular() && info.Mode().Perm() == mode {
		if old, readErr := readRegistrationFile(filename); readErr == nil && bytes.Equal(old, content) {
			return false, nil
		}
	}
	return true, atomicWrite(filename, content, mode)
}

func atomicWrite(filename string, content []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(filename), "."+filepath.Base(filename)+".tmp-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err = tmp.Chmod(mode); err == nil {
		_, err = tmp.Write(content)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(tmpName, filename); err != nil {
		return err
	}
	return os.Chmod(filename, mode)
}
