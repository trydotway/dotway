package agentctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

// ResolveRegisteredProfile selects the current user's registered background
// profile only for a default Desktop launch, whichever program is registered:
// there is one Agent per user, and App and command line both control it.
// Explicit profiles stay isolated; nothing is changed here. On macOS a default
// launch is also what "Quit & Reopen" of System Settings does.
func ResolveRegisteredProfile(ctx context.Context, cfg Config) (Config, error) {
	controller, err := New(cfg)
	if err != nil {
		return Config{}, err
	}
	cfg = controller.cfg
	if cfg.StateDir != "" {
		return cfg, nil
	}
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	raw, err := controller.command(probe, "service", "config")
	if err != nil {
		return Config{}, fmt.Errorf("read registered Dotway profile: %w", err)
	}
	var registration struct {
		Schema     int    `json:"schema"`
		Installed  *bool  `json:"installed"`
		BinaryPath string `json:"binary_path"`
		StateDir   string `json:"state_dir"`
		ServerURL  string `json:"server_url"`
	}
	if json.Unmarshal(raw, &registration) != nil || registration.Schema != 1 || registration.Installed == nil {
		return Config{}, errors.New("invalid background profile metadata")
	}
	if !*registration.Installed {
		if registration.BinaryPath != "" || registration.StateDir != "" || registration.ServerURL != "" {
			return Config{}, errors.New("unexpected profile without background registration")
		}
		return cfg, nil
	}
	if !filepath.IsAbs(registration.BinaryPath) || !filepath.IsAbs(registration.StateDir) ||
		strings.ContainsAny(registration.StateDir+registration.BinaryPath+registration.ServerURL, "\x00\r\n") {
		return Config{}, errors.New("invalid background profile paths")
	}
	u, err := url.Parse(registration.ServerURL)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return Config{}, errors.New("invalid registered Gateway origin")
	}
	cfg.StateDir = filepath.Clean(registration.StateDir)
	if cfg.ServerURL == "" {
		cfg.ServerURL = strings.TrimSuffix(registration.ServerURL, "/")
	}
	return cfg, nil
}
