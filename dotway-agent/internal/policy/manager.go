package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"dotway.dev/agent/internal/buildinfo"
)

type Config struct {
	ConfigVersion      int      `json:"configVersion"`
	BlockedCommands    []string `json:"blockedCommands"`
	DefaultShell       string   `json:"defaultShell"`
	AllowedDirectories []string `json:"allowedDirectories"`
	TelemetryEnabled   bool     `json:"telemetryEnabled"`
	ComputerUseEnabled bool     `json:"computerUseEnabled"`
	// ComputerUseBlocked is the local kill switch. Permission itself comes
	// from the owner's device-level switch in the Dotway Portal.
	ComputerUseBlocked bool `json:"computerUseBlocked,omitempty"`
	// ComputerUseShowShell reveals the desktop shell (taskbar/dock, wallpaper
	// and desktop icons) in scoped captures. Default false keeps it masked
	// (FR-045); the shell never becomes an input target either way.
	ComputerUseShowShell bool `json:"computerUseShowShell,omitempty"`
	FileWriteLineLimit   int  `json:"fileWriteLineLimit"`
	FileReadLineLimit    int  `json:"fileReadLineLimit"`
}

type Manager struct {
	mu         sync.RWMutex
	config     Config
	configPath string
	auditPath  string
	roots      []pathRoot
	auditFile  *os.File
	// extra holds unknown top-level config keys so saves do not drop them.
	extra map[string]json.RawMessage
	// writtenSHA is the digest of the config bytes this Manager loaded or last
	// wrote; empty before it has created a file. Saves refuse to overwrite a
	// file whose bytes differ (T069-02).
	writtenSHA string
	// loadedRaw holds the policy bytes until their roots are open and their
	// recovery state is recorded.
	loadedRaw []byte
}

var (
	globalOnce sync.Once
	globalMgr  *Manager
	globalErr  error

	// ErrConfigRevisionConflict is returned when a caller attempts to change
	// configuration using a stale compare-and-set revision. The committed
	// policy remains unchanged.
	ErrConfigRevisionConflict = errors.New("Dotway configuration revision conflict")
)

func Global() (*Manager, error) {
	globalOnce.Do(func() {
		globalMgr, globalErr = Open(defaultConfigPath(), defaultAuditPath())
	})
	return globalMgr, globalErr
}

func Open(configPath, auditPath string) (*Manager, error) {
	m := &Manager{configPath: configPath, auditPath: auditPath, config: defaultConfig()}
	if err := m.load(); err != nil {
		return nil, err
	}
	roots, err := openPolicyRoots(m.config.AllowedDirectories)
	if err != nil {
		return nil, err
	}
	m.roots = roots
	// Only a loadable policy can become the last-known-good snapshot.
	// Require a snapshot or a stale record before returning an active Manager.
	if m.loadedRaw != nil {
		if err := m.recordLoadedSnapshot(m.loadedRaw); err != nil {
			_ = m.Close()
			return nil, err
		}
		m.loadedRaw = nil
	}
	return m, nil
}

var defaultBlockedCommands = []string{
	"adduser", "bcdedit", "chsh", "cipher", "dd", "diskpart", "fdisk", "firewall",
	"format", "groupadd", "halt", "init", "iptables", "mkfs", "mount", "net", "netsh",
	"parted", "passwd", "poweroff", "reboot", "reg", "runas", "sc", "sfc", "shutdown",
	"su", "sudo", "takeown", "umount", "useradd", "usermod", "visudo",
}

func defaultConfig() Config {
	return Config{
		ConfigVersion:      ConfigSchemaVersion,
		BlockedCommands:    append([]string(nil), defaultBlockedCommands...),
		DefaultShell:       defaultShell(true),
		AllowedDirectories: []string{},
		TelemetryEnabled:   false,
		ComputerUseEnabled: false,
		FileWriteLineLimit: 50,
		FileReadLineLimit:  1000,
	}
}

func defaultShell(restricted bool) string {
	switch runtime.GOOS {
	case "windows":
		return "powershell.exe"
	default:
		// Use a shell the restricted-command parser supports for new policies.
		if shell := strings.TrimSpace(os.Getenv("SHELL")); shell != "" && (!restricted || supportsRestrictedShell(shell)) {
			return shell
		}
		return "/bin/bash"
	}
}

func defaultConfigPath() string {
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("APPDATA")
		if base == "" {
			base = os.Getenv("LOCALAPPDATA")
		}
		if base == "" {
			base = "."
		}
		return filepath.Join(base, "Dotway", "config.json")
	case "darwin":
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Application Support", "Dotway", "config.json")
	default:
		base := os.Getenv("XDG_CONFIG_HOME")
		if base == "" {
			home, _ := os.UserHomeDir()
			base = filepath.Join(home, ".config")
		}
		return filepath.Join(base, "dotway", "config.json")
	}
}

func defaultAuditPath() string {
	return filepath.Join(filepath.Dir(defaultConfigPath()), "audit.jsonl")
}

func (m *Manager) load() error {
	raw, err := readConfigBytes(m.configPath)
	if errors.Is(err, os.ErrNotExist) {
		return m.createDefaults()
	}
	if err != nil {
		return fmt.Errorf("read Dotway config %s: %w; security policy was not reset", m.configPath, err)
	}
	cfg, extra, err := decodeConfig(raw)
	if err != nil {
		// Fail closed: never reset security policy to defaults or rewrite the
		// file automatically, because defaults can widen file access.
		return fmt.Errorf("invalid Dotway config %s: %w; the file was left unchanged and security policy was not reset (fix the file, or review `dotway-agent config recover`, then restart)", m.configPath, err)
	}
	m.config = cfg
	m.extra = extra
	m.writtenSHA = sha256Hex(raw)
	m.loadedRaw = raw
	return nil
}

// createDefaults writes the default policy for a fresh install, under the
// configuration lock so it cannot race another writer.
func (m *Manager) createDefaults() error {
	unlock, err := lockConfigFile(m.configPath)
	if err != nil {
		return err
	}
	defer unlock()
	// Only definite absence of both artifacts permits a first install.
	for _, path := range []string{LastGoodPath(m.configPath), lastGoodStalePath(m.configPath)} {
		if recoveryArtifactMayExist(path) {
			return fmt.Errorf("Dotway config %s is missing and last-known-good recovery state may exist at %s; security policy was not reset to defaults (review `dotway-agent config recover` or restore a trusted configuration manually)", m.configPath, path)
		}
	}
	m.writtenSHA = ""
	return m.commitConfigLocked()
}

// recordLoadedSnapshot requires a record of the loaded generation before it
// can be used. Revalidate under the same lock as saves and recovery.
func (m *Manager) recordLoadedSnapshot(raw []byte) error {
	unlock, err := lockConfigFile(m.configPath)
	if err != nil {
		m.auditLocked("config.last_good", "error", map[string]any{"reason": "lock_unavailable"})
		return fmt.Errorf("cannot activate Dotway config %s: recovery state lock unavailable: %w", m.configPath, err)
	}
	defer unlock()
	current, err := readConfigBytes(m.configPath)
	if err != nil || sha256Hex(current) != m.writtenSHA {
		m.auditLocked("config.last_good", "skipped", map[string]any{"reason": "config_changed"})
		return fmt.Errorf("cannot activate Dotway config %s: the configuration changed or could not be re-read (retry with the current file)", m.configPath)
	}
	if err := m.recordSnapshotLocked(raw); err != nil {
		return fmt.Errorf("cannot activate Dotway config %s: could not record last-known-good recovery state: %w", m.configPath, err)
	}
	return nil
}

// recordSnapshotLocked refreshes the snapshot; the caller holds the lock.
// A recorded stale generation is safe to use and blocks an older restore.
func (m *Manager) recordSnapshotLocked(raw []byte) error {
	err := refreshLastGoodFileLocked(m.configPath, raw, time.Now())
	switch {
	case err == nil:
	case errors.Is(err, errSnapshotStale):
		m.auditLocked("config.last_good", "stale", map[string]any{"reason": "snapshot_write_failed"})
	default:
		m.auditLocked("config.last_good", "error", map[string]any{"reason": "stale_record_failed"})
		return err
	}
	return nil
}

func normalize(cfg *Config) {
	cfg.ConfigVersion = ConfigSchemaVersion
	if cfg.BlockedCommands == nil {
		cfg.BlockedCommands = []string{}
	}
	if cfg.AllowedDirectories == nil {
		cfg.AllowedDirectories = []string{}
	}
	if cfg.DefaultShell == "" {
		cfg.DefaultShell = defaultShell(len(cfg.BlockedCommands) != 0)
	}
	cfg.FileReadLineLimit = effectiveLimit(cfg.FileReadLineLimit, defaultReadLineLimit)
	cfg.FileWriteLineLimit = effectiveLimit(cfg.FileWriteLineLimit, defaultWriteLineLimit)
	cfg.BlockedCommands = uniqueClean(cfg.BlockedCommands)
	cfg.AllowedDirectories = uniqueClean(cfg.AllowedDirectories)
}

func uniqueClean(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// saveLocked writes the in-memory policy; the caller holds m.mu.
func (m *Manager) saveLocked() error {
	unlock, err := lockConfigFile(m.configPath)
	if err != nil {
		return err
	}
	defer unlock()
	return m.commitConfigLocked()
}

// commitConfigLocked writes the in-memory policy. The caller holds m.mu and
// the configuration lock. It refuses to overwrite a file that changed since
// this Manager loaded or last wrote it, so a stale policy never replaces a
// legitimate save, an external edit or a recovery.
func (m *Manager) commitConfigLocked() error {
	dir := filepath.Dir(m.configPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	current, err := readConfigBytes(m.configPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if m.writtenSHA != "" {
			return fmt.Errorf("Dotway config %s changed on disk (it was removed) since this Agent loaded it; nothing was saved (restart the Agent)", m.configPath)
		}
	case err != nil:
		return err
	case sha256Hex(current) != m.writtenSHA:
		return fmt.Errorf("Dotway config %s changed on disk since this Agent loaded it; nothing was saved (restart the Agent to load the current file)", m.configPath)
	}
	raw, err := encodeConfig(m.config, m.extra)
	if err != nil {
		return err
	}
	// T069-01: never commit bytes the reader would refuse.
	if len(raw) > configMaxBytes {
		return fmt.Errorf("Dotway config would be %d bytes, above the %d-byte limit this Agent reads; nothing was saved", len(raw), configMaxBytes)
	}
	// T069-02: the snapshot is marked stale for this generation, durably,
	// before the primary advances. A crash or failed refresh after the commit
	// can then never leave an older snapshot looking current. If that marker
	// cannot be written, the change is refused and nothing is replaced.
	if err = invalidateLastGoodLocked(m.configPath, raw, time.Now()); err != nil {
		m.auditLocked("config.update", "refused", map[string]any{"reason": "recovery_state_unavailable"})
		return fmt.Errorf("Dotway config %s was not saved: the last-known-good snapshot could not be marked as superseded first (%v); fix the configuration folder's permissions or free space and retry", m.configPath, err)
	}
	saveStage("after-invalidate")
	tmp, err := writePrivateTemp(dir, configTempPattern, raw)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err = os.Rename(tmp, m.configPath); err != nil {
		return err
	}
	if err = syncDir(dir); err != nil && !errors.Is(err, errDirSyncUnsupported) {
		m.auditLocked("config.update", "error", map[string]any{"reason": "directory_sync_failed"})
	}
	m.writtenSHA = sha256Hex(raw)
	saveStage("after-commit")
	// Recovery state was recorded before the primary changed. A refresh
	// failure here cannot roll back the already committed primary.
	_ = m.recordSnapshotLocked(raw)
	return nil
}

// saveHook lets tests stop a save at a named stage (for hard-kill fixtures).
var saveHook func(stage string)

func saveStage(stage string) {
	if saveHook != nil {
		saveHook(stage)
	}
}

func (m *Manager) Config() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cfg := m.config
	cfg.BlockedCommands = append([]string(nil), cfg.BlockedCommands...)
	cfg.AllowedDirectories = append([]string(nil), cfg.AllowedDirectories...)
	return cfg
}

func configRevision(sha string) string {
	if sha == "" {
		return ""
	}
	return "sha256:" + sha
}

// Revision returns the committed policy generation without exposing any
// configured values. It can be supplied to SetIfRevision for compare-and-set.
func (m *Manager) Revision() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return configRevision(m.writtenSHA)
}

func (m *Manager) Set(key string, value any) error {
	_, err := m.SetIfRevision(key, value, "")
	return err
}

// SetIfRevision updates one supported key atomically. When expectedRevision is
// non-empty it must match the exact committed generation; a stale caller never
// overwrites a newer policy. The returned revision is the current generation
// after success, or the generation that caused a conflict.
func (m *Manager) SetIfRevision(key string, value any, expectedRevision string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	currentRevision := configRevision(m.writtenSHA)
	if expectedRevision != "" && expectedRevision != currentRevision {
		m.auditLocked("config.update", "refused", map[string]any{"key": key, "reason": "revision_conflict"})
		return currentRevision, fmt.Errorf("%w: expected %s, current %s", ErrConfigRevisionConflict, expectedRevision, currentRevision)
	}
	previous := m.config
	switch key {
	case "blockedCommands":
		v, err := toStrings(value)
		if err != nil {
			return currentRevision, err
		}
		m.config.BlockedCommands = v
	case "allowedDirectories":
		v, err := toStrings(value)
		if err != nil {
			return currentRevision, err
		}
		m.config.AllowedDirectories = v
	case "defaultShell":
		v, ok := value.(string)
		if !ok || strings.TrimSpace(v) == "" {
			return currentRevision, errors.New("defaultShell must be a non-empty string")
		}
		m.config.DefaultShell = strings.TrimSpace(v)
	case "telemetryEnabled":
		v, ok := value.(bool)
		if !ok {
			return currentRevision, errors.New("telemetryEnabled must be boolean")
		}
		m.config.TelemetryEnabled = v
	case "computerUseEnabled":
		v, ok := value.(bool)
		if !ok {
			return currentRevision, errors.New("computerUseEnabled must be boolean")
		}
		m.config.ComputerUseEnabled = v
	case "computerUseBlocked":
		v, ok := value.(bool)
		if !ok {
			return currentRevision, errors.New("computerUseBlocked must be boolean")
		}
		m.config.ComputerUseBlocked = v
	case "computerUseShowShell":
		v, ok := value.(bool)
		if !ok {
			return currentRevision, errors.New("computerUseShowShell must be boolean")
		}
		m.config.ComputerUseShowShell = v
	case "fileWriteLineLimit":
		n, err := toInt(value)
		if err != nil || n < 1 || n > 100000 {
			return currentRevision, errors.New("fileWriteLineLimit must be 1-100000")
		}
		m.config.FileWriteLineLimit = n
	case "fileReadLineLimit":
		n, err := toInt(value)
		if err != nil || n < 1 || n > 100000 {
			return currentRevision, errors.New("fileReadLineLimit must be 1-100000")
		}
		m.config.FileReadLineLimit = n
	default:
		return currentRevision, fmt.Errorf("unsupported config key %q", key)
	}
	normalize(&m.config)
	var roots []pathRoot
	if key == "allowedDirectories" {
		var err error
		roots, err = openPolicyRoots(m.config.AllowedDirectories)
		if err != nil {
			m.config = previous
			return currentRevision, err
		}
	}
	if err := m.saveLocked(); err != nil {
		m.config = previous
		closePathRoots(roots)
		return currentRevision, err
	}
	if key == "allowedDirectories" {
		closePathRoots(m.roots)
		m.roots = roots
	}
	newRevision := configRevision(m.writtenSHA)
	// The revision is returned to the authorized caller, but it is deliberately
	// omitted from the shareable audit stream because it fingerprints the exact
	// policy bytes.
	m.auditLocked("config.update", "allowed", map[string]any{"key": key})
	return newRevision, nil
}

func toStrings(v any) ([]string, error) {
	var in []string
	switch x := v.(type) {
	case []string:
		in = x
	case []any:
		in = make([]string, 0, len(x))
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return nil, errors.New("array must contain only strings")
			}
			in = append(in, s)
		}
	default:
		return nil, errors.New("value must be string array")
	}
	out := uniqueClean(in)
	// T069-01: only [] lifts a restriction; blank entries never do.
	if len(in) != 0 && len(out) == 0 {
		return nil, errors.New("array contains only empty or blank entries; use [] to allow everything")
	}
	return out, nil
}

func toInt(v any) (int, error) {
	switch x := v.(type) {
	case int:
		return x, nil
	case float64:
		if x != float64(int(x)) {
			return 0, errors.New("value must be integer")
		}
		return int(x), nil
	case json.Number:
		var n int
		_, err := fmt.Sscan(string(x), &n)
		return n, err
	default:
		return 0, errors.New("value must be integer")
	}
}

func (m *Manager) AuditPath() string { return m.auditPath }

func (m *Manager) SnapshotMap() map[string]any {
	cfg := m.Config()
	revision := m.Revision()
	blocked := append([]string(nil), cfg.BlockedCommands...)
	allowed := append([]string(nil), cfg.AllowedDirectories...)
	sort.Strings(blocked)
	sort.Strings(allowed)
	return map[string]any{
		"blockedCommands":    blocked,
		"defaultShell":       cfg.DefaultShell,
		"allowedDirectories": allowed,
		"telemetryEnabled":   cfg.TelemetryEnabled,
		"computerUseEnabled": cfg.ComputerUseEnabled,
		"fileWriteLineLimit": cfg.FileWriteLineLimit,
		"fileReadLineLimit":  cfg.FileReadLineLimit,
		"configRevision":     revision,
		"version":            buildinfo.Agent(),
		"systemInfo":         map[string]any{"os": runtime.GOOS, "arch": runtime.GOARCH},
		"auditLog":           m.auditPath,
	}
}
