package broker

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

type Config struct {
	Endpoint      string `json:"endpoint"`
	KeyFile       string `json:"keyFile"`
	ProfileFile   string `json:"profileFile,omitempty"`
	AuditFile     string `json:"auditFile,omitempty"`
	MaxConcurrent int    `json:"maxConcurrent,omitempty"`
	SocketGID     *int   `json:"socketGid,omitempty"`
}

func (c Config) Valid() bool {
	return strings.TrimSpace(c.Endpoint) != "" && strings.TrimSpace(c.KeyFile) != ""
}

func normalize(c Config) (Config, error) {
	c.Endpoint = strings.TrimSpace(c.Endpoint)
	c.KeyFile = strings.TrimSpace(c.KeyFile)
	c.ProfileFile = strings.TrimSpace(c.ProfileFile)
	c.AuditFile = strings.TrimSpace(c.AuditFile)
	if !c.Valid() {
		return Config{}, errors.New("privileged broker endpoint and key file are required")
	}
	if c.MaxConcurrent == 0 {
		c.MaxConcurrent = 4
	}
	if c.MaxConcurrent < 1 || c.MaxConcurrent > 32 {
		return Config{}, errors.New("invalid privileged broker concurrency")
	}
	if c.SocketGID != nil && *c.SocketGID < 0 {
		return Config{}, errors.New("invalid socket gid")
	}
	return c, nil
}

func FromEnv(env map[string]string) (Config, bool, error) {
	get := func(key string) string { return env[key] }
	endpoint := get("DOTWAY_PRIVILEGED_BROKER_ENDPOINT")
	keyFile := get("DOTWAY_PRIVILEGED_BROKER_KEY_FILE")
	if endpoint == "" || keyFile == "" {
		// Internal migration compatibility only. New Dotway installs emit DOTWAY_*.
		endpoint = get("DOTB_PRIVILEGED_BROKER_ENDPOINT")
		keyFile = get("DOTB_PRIVILEGED_BROKER_KEY_FILE")
	}
	if endpoint == "" || keyFile == "" {
		return Config{}, false, nil
	}
	max := 4
	if raw := firstNonEmpty(get("DOTWAY_PRIVILEGED_BROKER_MAX_CONCURRENCY"), get("DOTB_PRIVILEGED_BROKER_MAX_CONCURRENCY")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			max = n
		}
	}
	var gid *int
	if raw := firstNonEmpty(get("DOTWAY_PRIVILEGED_BROKER_SOCKET_GID"), get("DOTB_PRIVILEGED_BROKER_SOCKET_GID")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			gid = &n
		}
	}
	c := Config{
		Endpoint: endpoint, KeyFile: keyFile,
		ProfileFile:   firstNonEmpty(get("DOTWAY_PRIVILEGED_BROKER_PROFILE_FILE"), get("DOTB_PRIVILEGED_BROKER_PROFILE_FILE")),
		AuditFile:     firstNonEmpty(get("DOTWAY_PRIVILEGED_BROKER_AUDIT_FILE"), get("DOTB_PRIVILEGED_BROKER_AUDIT_FILE")),
		MaxConcurrent: max, SocketGID: gid,
	}
	c, err := normalize(c)
	return c, err == nil, err
}

func envMap() map[string]string {
	out := map[string]string{}
	for _, item := range os.Environ() {
		if i := strings.IndexByte(item, '='); i > 0 {
			out[item[:i]] = item[i+1:]
		}
	}
	return out
}

func ClientConfig() (Config, bool, error) {
	if c, ok, err := FromEnv(envMap()); ok || err != nil {
		return c, ok, err
	}
	return configFromFile(clientConfigPath())
}

func ServerConfig() (Config, bool, error) {
	if c, ok, err := FromEnv(envMap()); ok || err != nil {
		return c, ok, err
	}
	return configFromFile(serverConfigPath())
}

func configFromFile(path string) (Config, bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, false, nil
	}
	if err != nil {
		return Config{}, false, err
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return Config{}, false, errors.New("invalid privileged broker configuration")
	}
	c, err = normalize(c)
	return c, err == nil, err
}

func clientConfigPath() string {
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("ProgramData")
		if base == "" {
			base = os.Getenv("PROGRAMDATA")
		}
		if base == "" {
			base = `C:\ProgramData`
		}
		return filepath.Join(base, "Dotway", "privileged-broker", "client.json")
	case "darwin":
		return "/Library/Application Support/Dotway/privileged-broker/client.json"
	default:
		return "/etc/dotway/privileged-broker-client.json"
	}
}

func serverConfigPath() string {
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("ProgramData")
		if base == "" {
			base = os.Getenv("PROGRAMDATA")
		}
		if base == "" {
			base = `C:\ProgramData`
		}
		return filepath.Join(base, "Dotway", "privileged-broker", "server.json")
	case "darwin":
		return "/Library/Application Support/Dotway/privileged-broker/server.json"
	default:
		return "/etc/dotway-privileged-broker/server.json"
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
