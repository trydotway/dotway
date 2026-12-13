package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Configuration recovery (T067; T069-02, T069-05, T069-06).
//
// Design rules:
//   - The Agent never restores or resets policy automatically. A corrupt or
//     newer-schema config fails closed, and a missing config fails closed when
//     a snapshot or stale marker shows that a policy may have existed before.
//   - The last-known-good (LKG) snapshot is a checksummed copy of the last
//     configuration that was applied: saved by the Agent, or loaded with its
//     allowed directories opened. If a refresh fails, a stale record must
//     name the applied configuration before its use, and recovery refuses the
//     older snapshot.
//   - Restoring is an explicit operator action bound to a reviewed plan. The
//     plan ID fingerprints the decision, the current config generation and the
//     snapshot; apply refuses when any of them changed.
//   - Legitimate writers (Agent saves, snapshot refreshes and recovery) are
//     serialized across processes by an exclusive lock beside the config.
//   - The transaction never moves or deletes the current file before commit.
//     It copies it to a quarantine file, stages the replacement, revalidates
//     the current file, renames atomically and syncs the directory, so a crash
//     leaves either the original or the restored file in place.
//   - Every apply attempt records a minimal audit outcome (config.recover with
//     a reason code), which does not depend on the primary config loading.

const (
	lastGoodType      = "dotway-config-last-good"
	lastGoodSchema    = 1
	lastGoodMaxBytes  = 1 << 20
	staleType         = "dotway-config-last-good-stale"
	staleSchema       = 1
	staleMaxBytes     = 4 << 10
	quarantineLayout  = "20060102T150405Z"
	lastGoodTempGlob  = ".dotway-last-good-*"
	configTempPattern = ".dotway-config-*"
	planIDLength      = 16
)

var errSnapshotStale = errors.New("last-known-good snapshot could not be refreshed")

type lastGoodEnvelope struct {
	Type    string `json:"type"`
	Schema  int    `json:"schema"`
	SavedAt string `json:"savedAt"`
	SHA256  string `json:"sha256"`
	Config  string `json:"config"`
}

type staleRecord struct {
	Type         string `json:"type"`
	Schema       int    `json:"schema"`
	ConfigSHA256 string `json:"configSha256"`
	RecordedAt   string `json:"recordedAt"`
}

// LastGoodPath returns the snapshot path beside a config file, for example
// config.json -> config.last-good.json.
func LastGoodPath(configPath string) string {
	return strings.TrimSuffix(configPath, filepath.Ext(configPath)) + ".last-good.json"
}

func lastGoodStalePath(configPath string) string {
	return strings.TrimSuffix(configPath, filepath.Ext(configPath)) + ".last-good.stale"
}

// An uninspectable artifact is also evidence against treating the config as
// fresh. Check the entry itself so a dangling link counts as prior state.
func recoveryArtifactMayExist(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

type LastGoodInfo struct {
	Path               string `json:"path"`
	Present            bool   `json:"present"`
	Valid              bool   `json:"valid"`
	Stale              bool   `json:"stale"`
	Problem            string `json:"problem,omitempty"`
	SavedAt            string `json:"saved_at,omitempty"`
	SHA256             string `json:"sha256,omitempty"`
	AllowedDirectories int    `json:"allowed_directories"`
	BlockedCommands    int    `json:"blocked_commands"`
}

type RecoveryPlan struct {
	ID          string       `json:"plan_id"`
	ConfigPath  string       `json:"config_path"`
	ConfigState string       `json:"config_state"`
	LastGood    LastGoodInfo `json:"last_good"`
	Action      string       `json:"action"` // none, restore_last_good or blocked
	ReasonCode  string       `json:"reason_code"`
	Reason      string       `json:"reason"`
	AccessNotes []string     `json:"access_notes"`
	generation  string       // sha256 of the current bytes, "missing" or "unreadable"
}

type RecoveryRequest struct {
	ConfigPath string
	AuditPath  string // receives the config.recover outcome; empty disables it
	PlanID     string // ID of the reviewed plan; required
	Now        time.Time
}

type RecoveryResult struct {
	Plan            RecoveryPlan `json:"plan"`
	Outcome         string       `json:"outcome"` // restored, refused, conflict or failed
	Restored        bool         `json:"restored"`
	DirectorySynced bool         `json:"directory_synced"`
	QuarantinedAs   string       `json:"quarantined_as,omitempty"`
	SHA256          string       `json:"sha256,omitempty"`
}

// recoveryFault lets tests simulate an interruption at a named stage.
var recoveryFault func(stage string) error

func faultAt(stage string) error {
	if recoveryFault == nil {
		return nil
	}
	return recoveryFault(stage)
}

// lastGoodWriteFault lets tests simulate a failed snapshot refresh;
// staleRecordWriteFault a failed staleness record.
var lastGoodWriteFault, staleRecordWriteFault func() error

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// writeLastGood atomically stores a checksummed snapshot of applied config bytes.
func writeLastGood(configPath string, raw []byte, now time.Time) error {
	if lastGoodWriteFault != nil {
		if err := lastGoodWriteFault(); err != nil {
			return err
		}
	}
	env := lastGoodEnvelope{Type: lastGoodType, Schema: lastGoodSchema, SavedAt: now.UTC().Format(time.RFC3339), SHA256: sha256Hex(raw), Config: string(raw)}
	encoded, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return err
	}
	return atomicReplace(LastGoodPath(configPath), append(encoded, '\n'), lastGoodTempGlob)
}

func atomicReplace(path string, raw []byte, pattern string) error {
	tmp, err := writePrivateTemp(filepath.Dir(path), pattern, raw)
	if err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return ignoreUnsupportedSync(syncDir(filepath.Dir(path)))
}

// writeStaleRecord durably records that the configuration with digest sum
// was applied (or is about to be) without a matching snapshot.
func writeStaleRecord(configPath, sum string, now time.Time) error {
	if staleRecordWriteFault != nil {
		if err := staleRecordWriteFault(); err != nil {
			return err
		}
	}
	rec, _ := json.Marshal(staleRecord{Type: staleType, Schema: staleSchema, ConfigSHA256: sum, RecordedAt: now.UTC().Format(time.RFC3339)})
	return atomicReplace(lastGoodStalePath(configPath), append(rec, '\n'), lastGoodTempGlob)
}

// staleRecordNames reports whether a verified staleness record already names
// the configuration digest sum.
func staleRecordNames(configPath, sum string) bool {
	raw, err := readVerifiedRegular(lastGoodStalePath(configPath), staleMaxBytes)
	if err != nil {
		return false
	}
	var rec staleRecord
	return json.Unmarshal(raw, &rec) == nil && rec.Type == staleType && rec.Schema == staleSchema && rec.ConfigSHA256 == sum
}

// invalidateLastGoodLocked marks the snapshot as superseded by raw before the
// primary configuration is replaced (T069-02). Nothing is written when the
// verified snapshot already holds raw. The caller holds the configuration lock.
func invalidateLastGoodLocked(configPath string, raw []byte, now time.Time) error {
	sum := sha256Hex(raw)
	if _, _, info := readLastGood(configPath); info.Valid && info.SHA256 == sum {
		return nil
	}
	return writeStaleRecord(configPath, sum, now)
}

// refreshLastGoodFileLocked records raw, the applied configuration that is
// still on disk, as the snapshot. The caller holds the configuration lock.
func refreshLastGoodFileLocked(configPath string, raw []byte, now time.Time) error {
	sum := sha256Hex(raw)
	if _, _, info := readLastGood(configPath); info.Valid && info.SHA256 == sum {
		_ = os.Remove(lastGoodStalePath(configPath))
		return nil
	}
	if err := writeLastGood(configPath, raw, now); err != nil {
		// A save marks staleness before it commits; a load may have to now.
		if staleRecordNames(configPath, sum) {
			return errSnapshotStale
		}
		if recErr := writeStaleRecord(configPath, sum, now); recErr != nil {
			return fmt.Errorf("snapshot refresh failed and staleness could not be recorded: %w", err)
		}
		return errSnapshotStale
	}
	_ = os.Remove(lastGoodStalePath(configPath))
	return nil
}

// snapshotIsStale reports whether a later applied configuration could not be
// snapshotted. An unreadable stale record counts as stale (fail closed).
func snapshotIsStale(configPath, snapshotSHA string) bool {
	raw, err := readVerifiedRegular(lastGoodStalePath(configPath), staleMaxBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	var rec staleRecord
	if json.Unmarshal(raw, &rec) != nil || rec.Type != staleType || rec.Schema != staleSchema {
		return true
	}
	return rec.ConfigSHA256 != snapshotSHA
}

// readLastGood verifies a snapshot through a pinned handle and returns its
// exact config bytes. Byte integrity (checksum), policy validity (the strict
// parse) and freshness (no stale record) are checked separately.
func readLastGood(configPath string) ([]byte, Config, LastGoodInfo) {
	info := LastGoodInfo{Path: LastGoodPath(configPath)}
	raw, err := readVerifiedRegular(info.Path, lastGoodMaxBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, Config{}, info
	}
	info.Present = true
	switch {
	case errors.Is(err, errNotRegular):
		info.Problem = "last-known-good is not a regular file"
	case errors.Is(err, errChangedDuringOpen):
		info.Problem = "last-known-good changed while it was being read"
	case errors.Is(err, errTooLarge):
		info.Problem = "last-known-good exceeds the size limit"
	case err != nil:
		info.Problem = "last-known-good cannot be read"
	}
	if err != nil {
		return nil, Config{}, info
	}
	var env lastGoodEnvelope
	if json.Unmarshal(raw, &env) != nil || env.Type != lastGoodType || env.Schema != lastGoodSchema {
		info.Problem = "last-known-good envelope is invalid"
		return nil, Config{}, info
	}
	info.SavedAt, info.SHA256 = env.SavedAt, env.SHA256
	configRaw := []byte(env.Config)
	if sha256Hex(configRaw) != env.SHA256 {
		info.Problem = "last-known-good checksum does not match"
		return nil, Config{}, info
	}
	p := parseConfig(configRaw)
	if p.state != "valid" && p.state != "attention" {
		info.Problem = "last-known-good configuration is not loadable by this Agent"
		return nil, Config{}, info
	}
	info.Valid = true
	info.Stale = snapshotIsStale(configPath, env.SHA256)
	info.AllowedDirectories, info.BlockedCommands = len(p.cfg.AllowedDirectories), len(p.cfg.BlockedCommands)
	return configRaw, p.cfg, info
}

// reportFromBytes builds the inspector report for bytes already read.
func reportFromBytes(path string, raw []byte, readErr error) ConfigReport {
	rep := ConfigReport{Path: path, Findings: []ConfigFinding{}}
	if errors.Is(readErr, fs.ErrNotExist) {
		rep.State = "missing"
		return rep
	}
	if readErr != nil {
		rep.State = "unreadable"
		detail := "read error"
		switch {
		case errors.Is(readErr, fs.ErrPermission):
			detail = "permission denied"
		case strings.Contains(readErr.Error(), "regular file"):
			detail = "not a regular file"
		case strings.Contains(readErr.Error(), "limit"):
			detail = fmt.Sprintf("larger than %d bytes", configMaxBytes)
		}
		rep.Findings = append(rep.Findings, ConfigFinding{Code: "unreadable", Detail: detail})
		return rep
	}
	p := parseConfig(raw)
	rep.State, rep.SchemaVersion, rep.Findings = p.state, p.version, p.findings
	if p.state == "valid" || p.state == "attention" {
		rep.AllowedDirectories, rep.BlockedCommands = len(p.cfg.AllowedDirectories), len(p.cfg.BlockedCommands)
	}
	return rep
}

func configGeneration(raw []byte, readErr error) string {
	switch {
	case errors.Is(readErr, fs.ErrNotExist):
		return "missing"
	case readErr != nil:
		return "unreadable"
	default:
		return "sha256:" + sha256Hex(raw)
	}
}

func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// PlanConfigRecovery is read-only and never exposes configured values.
func PlanConfigRecovery(configPath string) RecoveryPlan {
	plan, _, _ := planRecovery(configPath)
	return plan
}

// planRecovery also returns the observed config bytes and the verified
// snapshot bytes, so a transaction commits exactly what was reviewed.
func planRecovery(configPath string) (RecoveryPlan, []byte, []byte) {
	current, readErr := readConfigBytes(configPath)
	report := reportFromBytes(configPath, current, readErr)
	snapshot, cfg, lastGood := readLastGood(configPath)
	plan := RecoveryPlan{ConfigPath: configPath, ConfigState: report.State, LastGood: lastGood, Action: "blocked", AccessNotes: []string{}, generation: configGeneration(current, readErr)}
	block := func(code, reason string) {
		plan.ReasonCode, plan.Reason = code, reason
	}
	switch {
	case report.State == "valid" || report.State == "attention":
		plan.Action = "none"
		block("config_loads", "the configuration loads; recovery never replaces a loading policy (use set_config_value for policy changes)")
	case report.State == "unsupported_version":
		block("newer_schema", "the configuration was written by a newer Dotway; restoring an older policy could expand access, so upgrade the Agent instead")
	case report.State == "unreadable":
		block("unreadable_config", "the configuration cannot be read; fix its file permissions (recovery does not overwrite unreadable files)")
	case isSymlink(configPath):
		block("config_is_symlink", "the configuration path is a symbolic link; repair its target manually (recovery never replaces links)")
	case !lastGood.Present && recoveryArtifactMayExist(lastGoodStalePath(configPath)):
		block("last_good_stale", "no recoverable snapshot is available but prior recovery state may exist; restore a trusted configuration manually")
	case !lastGood.Present:
		block("no_last_good", "no last-known-good configuration exists; fix the file manually, or move it aside to start deliberately from defaults")
	case !lastGood.Valid:
		block("last_good_unverified", "the last-known-good configuration cannot be verified ("+lastGood.Problem+")")
	case lastGood.Stale:
		block("last_good_stale", "the last-known-good snapshot is older than the most recently applied configuration (its refresh failed); restoring it could undo later policy changes, so fix the file manually")
	default:
		plan.Action = "restore_last_good"
		code := "invalid_config"
		if report.State == "missing" {
			code = "missing_config"
		}
		block(code, fmt.Sprintf("the configuration is %s and a verified last-known-good snapshot from %s is available", report.State, lastGood.SavedAt))
		plan.AccessNotes = accessNotes(cfg)
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("dotway-recovery-plan/1\n%s\n%s\n%s\n%t", plan.Action, plan.generation, lastGood.SHA256, lastGood.Stale)))
	plan.ID = hex.EncodeToString(sum[:])[:planIDLength]
	if plan.Action != "restore_last_good" {
		snapshot = nil
	}
	return plan, current, snapshot
}

func accessNotes(cfg Config) []string {
	notes := []string{"tools currently fail closed; restoring re-enables them under the snapshot policy"}
	if len(cfg.AllowedDirectories) == 0 {
		notes = append(notes, "restores unrestricted file access: the snapshot has no allowedDirectories")
	} else {
		notes = append(notes, fmt.Sprintf("restores %d allowed directories", len(cfg.AllowedDirectories)))
	}
	if n := len(cfg.BlockedCommands); n < len(defaultBlockedCommands) {
		notes = append(notes, fmt.Sprintf("restores %d blocked commands, fewer than the %d built-in defaults", n, len(defaultBlockedCommands)))
	} else {
		notes = append(notes, fmt.Sprintf("restores %d blocked commands", n))
	}
	return notes
}

// ApplyConfigRecovery restores the verified last-known-good snapshot when the
// reviewed plan still holds. It must only run on an explicit operator request;
// a running Agent keeps its in-memory state until it is restarted.
func ApplyConfigRecovery(req RecoveryRequest) (RecoveryResult, error) {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	result := RecoveryResult{}
	finish := func(outcome, code string, err error) (RecoveryResult, error) {
		result.Outcome = outcome
		if req.AuditPath != "" {
			_ = AppendAuditRecord(req.AuditPath, "config.recover", outcome, map[string]any{"reason": code})
		}
		return result, err
	}
	if req.PlanID == "" {
		result.Plan = PlanConfigRecovery(req.ConfigPath)
		return finish("refused", "plan_required", errors.New("configuration recovery not applied: review the plan with `dotway-agent config recover` and pass its plan ID with --plan"))
	}
	unlock, err := lockConfigFile(req.ConfigPath)
	if err != nil {
		result.Plan = PlanConfigRecovery(req.ConfigPath)
		code := "lock_failed"
		if errors.Is(err, errConfigBusy) {
			code = "writer_busy"
		}
		return finish("conflict", code, fmt.Errorf("configuration recovery not applied: %w", err))
	}
	defer unlock()
	if err = faultAt("after-lock"); err != nil {
		return finish("failed", "interrupted", fmt.Errorf("configuration recovery not applied: %w", err))
	}

	plan, current, snapshot := planRecovery(req.ConfigPath)
	result.Plan = plan
	if plan.ID != req.PlanID {
		return finish("conflict", "plan_mismatch", errors.New("configuration recovery not applied: the configuration or its last-known-good snapshot changed since the plan was reviewed; review the new plan"))
	}
	if plan.Action != "restore_last_good" {
		return finish("refused", plan.ReasonCode, fmt.Errorf("configuration recovery not applied: %s", plan.Reason))
	}

	dir := filepath.Dir(req.ConfigPath)
	quarantine := ""
	abandon := func(outcome, code string, cause error) (RecoveryResult, error) {
		if quarantine != "" {
			_ = os.Remove(quarantine)
		}
		return finish(outcome, code, fmt.Errorf("configuration recovery not applied; nothing was replaced: %w", cause))
	}
	// 1. Preserve the current file as a quarantine copy; the original stays.
	if current != nil {
		if quarantine, err = writeQuarantineCopy(req.ConfigPath, current, now); err != nil {
			return abandon("failed", "quarantine_failed", err)
		}
	}
	if err = faultAt("after-quarantine"); err != nil {
		return abandon("failed", "interrupted", err)
	}
	// 2. Stage the replacement.
	tmp, err := writePrivateTemp(dir, configTempPattern, snapshot)
	if err != nil {
		return abandon("failed", "stage_failed", err)
	}
	defer os.Remove(tmp)
	if err = faultAt("after-temp"); err != nil {
		return abandon("failed", "interrupted", err)
	}
	if err = faultAt("before-commit"); err != nil {
		return abandon("failed", "interrupted", err)
	}
	// 3. The current file must still be exactly what was reviewed.
	now2, readErr := readConfigBytes(req.ConfigPath)
	if configGeneration(now2, readErr) != plan.generation || isSymlink(req.ConfigPath) {
		return abandon("conflict", "config_changed", errors.New("the configuration changed during recovery"))
	}
	// 4. Commit atomically. A missing config is created without replacing a
	// file that appeared meanwhile.
	if current != nil {
		err = os.Rename(tmp, req.ConfigPath)
	} else if err = os.Link(tmp, req.ConfigPath); errors.Is(err, fs.ErrExist) {
		return abandon("conflict", "config_changed", errors.New("a configuration file appeared during recovery"))
	}
	if err != nil {
		return abandon("failed", "commit_failed", err)
	}
	result.DirectorySynced = syncDir(dir) == nil
	_ = faultAt("after-commit")
	// 5. Verify what is now on disk.
	written, err := readConfigBytes(req.ConfigPath)
	if p := parseConfig(written); err != nil || sha256Hex(written) != plan.LastGood.SHA256 || (p.state != "valid" && p.state != "attention") {
		preserved := "none (the configuration was missing)"
		if quarantine != "" {
			preserved = filepath.Base(quarantine)
		}
		return finish("failed", "commit_unverified", fmt.Errorf("restored configuration could not be verified; the previous file is preserved as %s", preserved))
	}
	result.Restored, result.SHA256 = true, plan.LastGood.SHA256
	if quarantine != "" {
		result.QuarantinedAs = filepath.Base(quarantine)
	}
	return finish("restored", plan.ReasonCode, nil)
}

// ignoreUnsupportedSync keeps a write working where directories cannot be
// flushed; only a real flush failure is an error.
func ignoreUnsupportedSync(err error) error {
	if errors.Is(err, errDirSyncUnsupported) {
		return nil
	}
	return err
}

// writeQuarantineCopy durably stores the current bytes under a new, unique
// name beside the config without touching the original.
func writeQuarantineCopy(configPath string, raw []byte, now time.Time) (string, error) {
	base := configPath + ".invalid-" + now.UTC().Format(quarantineLayout)
	for attempt := 0; attempt < 100; attempt++ {
		name := uniqueQuarantineName(base)
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err = f.Write(raw); err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err == nil {
			err = ignoreUnsupportedSync(syncDir(filepath.Dir(name)))
		}
		if err != nil {
			_ = os.Remove(name)
			return "", err
		}
		return name, nil
	}
	return "", errors.New("no free quarantine name")
}

func uniqueQuarantineName(base string) string {
	name := base
	for i := 1; ; i++ {
		if _, err := os.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			return name
		}
		name = fmt.Sprintf("%s-%d", base, i)
	}
}
