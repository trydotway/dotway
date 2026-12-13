package service

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"strings"
)

// Registration describes only the current user's background integration. It
// never reads identity, pairing, credentials, or the network.
type Registration struct {
	Schema     int    `json:"schema"`
	Installed  bool   `json:"installed"`
	BinaryPath string `json:"binary_path,omitempty"`
	StateDir   string `json:"state_dir,omitempty"`
	ServerURL  string `json:"server_url,omitempty"`
}

func CurrentRegistration(ctx context.Context) (Registration, error) {
	cfg, err := registeredConfig(ctx)
	if errors.Is(err, os.ErrNotExist) {
		return Registration{Schema: 1}, nil
	}
	if err != nil {
		return Registration{}, err
	}
	if err = validateRegisteredConfig(cfg); err != nil {
		return Registration{}, err
	}
	return Registration{Schema: 1, Installed: true, BinaryPath: cfg.BinaryPath, StateDir: cfg.StateDir, ServerURL: cfg.ServerURL}, nil
}

func validateRegisteredConfig(cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	for _, s := range []string{cfg.BinaryPath, cfg.StateDir, cfg.ServerURL} {
		if strings.ContainsAny(s, "\x00\r\n") {
			return errors.New("invalid registered profile metadata")
		}
	}
	u, err := url.Parse(cfg.ServerURL)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid registered Gateway origin")
	}
	return nil
}

func readRegistrationFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 32768 {
		return nil, errors.New("background registration must be a bounded regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 32769))
	if err != nil {
		return nil, err
	}
	if len(data) > 32768 {
		return nil, errors.New("background registration exceeds the size limit")
	}
	return data, nil
}

func configFromServiceArgs(args []string) (Config, error) {
	if len(args) != 6 || args[1] != "service-run" || args[2] != "--state-dir" || args[4] != "--server" {
		return Config{}, errors.New("background registration does not use the supported Core arguments")
	}
	cfg := Config{BinaryPath: args[0], StateDir: args[3], ServerURL: args[5]}
	if err := validateRegisteredConfig(cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}
