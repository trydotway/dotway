package service

import (
	"context"
	"errors"
	"strings"
)

var ErrSystemServiceUnsupported = errors.New("Dotway system service is not supported on this platform")

// SystemConfig describes a machine-started Core that runs as an explicit,
// unprivileged operating-system account. The installer itself requires the
// platform's administrative privilege, but the Agent never inherits it.
type SystemConfig struct {
	Config
	RunAsUser string
}

func (c SystemConfig) Validate() error {
	if err := c.Config.Validate(); err != nil {
		return err
	}
	user := strings.TrimSpace(c.RunAsUser)
	if user == "" {
		return errors.New("Dotway system service requires --run-as-user")
	}
	if user != c.RunAsUser || strings.ContainsAny(user, "\x00\r\n") {
		return errors.New("invalid Dotway system service user")
	}
	return nil
}

// SystemRegistration contains share-safe service metadata only. It does not
// read the device identity, pairing, credentials, policy values or network.
type SystemRegistration struct {
	Schema     int    `json:"schema"`
	Installed  bool   `json:"installed"`
	Scope      string `json:"scope"`
	BinaryPath string `json:"binary_path,omitempty"`
	StateDir   string `json:"state_dir,omitempty"`
	ServerURL  string `json:"server_url,omitempty"`
	RunAsUser  string `json:"run_as_user,omitempty"`
}

func PreflightSystemInstall() error { return preflightSystemInstall() }

func InstallSystem(c SystemConfig) error {
	if err := c.Validate(); err != nil {
		return err
	}
	return installSystem(c)
}

func StartSystem() error { return startSystem() }

func StopSystem() error { return stopSystem() }

func RestartSystem() error {
	if err := stopSystem(); err != nil {
		return err
	}
	return startSystem()
}

func UninstallSystem() error { return uninstallSystem() }

func CurrentSystemStatus() (Status, error) { return statusSystem() }

func CurrentSystemRegistration(ctx context.Context) (SystemRegistration, error) {
	return currentSystemRegistration(ctx)
}
