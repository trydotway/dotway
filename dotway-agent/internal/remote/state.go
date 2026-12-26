package remote

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var lifecycleStates = map[string]bool{
	"not_enrolled": true, "logged_out": true, "stopped": true,
	"enrolled_offline": true, "offline": true, "connecting": true, "stopping": true,
	"reconnecting": true, "initializing_tools": true, "ready": true,
	"healthy": true, "degraded": true, "updating": true,
	"expected_reboot": true, "expected_shutdown": true,
	"auth_required": true, "revoked": true, "failed": true,
	"suspended": true, // approved, but not covered by the plan of the account
}

func DefaultStateDir() (string, error) {
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("APPDATA")
		if base == "" {
			return "", errors.New("APPDATA is unavailable")
		}
		return filepath.Join(base, "Dotway", "Agent"), nil
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, "Library", "Application Support", "Dotway", "Agent"), nil
	default:
		base := os.Getenv("XDG_CONFIG_HOME")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			base = filepath.Join(home, ".config")
		}
		return filepath.Join(base, "dotway", "agent"), nil
	}
}

func LegacyStateDir() (string, error) {
	if value := strings.TrimSpace(os.Getenv("DOTB_AGENT_STATE_DIR")); value != "" {
		return filepath.Clean(value), nil
	}
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("APPDATA")
		if base == "" {
			return "", errors.New("APPDATA is unavailable")
		}
		return filepath.Join(base, "dotb-mcp-agent"), nil
	default:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".config", "dotb-mcp-agent"), nil
	}
}

func ResolveStateDir(explicit string) (string, error) {
	if value := strings.TrimSpace(explicit); value != "" {
		if !filepath.IsAbs(value) {
			return "", errors.New("Dotway state directory must be absolute")
		}
		return filepath.Clean(value), nil
	}
	return DefaultStateDir()
}

func atomicWriteJSON(filename string, value any, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(filename), "."+filepath.Base(filename)+".tmp-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err = tmp.Chmod(mode); err == nil {
		_, err = tmp.Write(raw)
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

func WriteLifecycle(stateDir, state string, details map[string]any) error {
	if !lifecycleStates[state] {
		return fmt.Errorf("invalid Dotway lifecycle state %q", state)
	}
	return atomicWriteJSON(filepath.Join(stateDir, "lifecycle.json"), Lifecycle{
		Schema: 1, State: state, UpdatedAt: time.Now().UTC(), Details: details,
	}, 0o600)
}

func ReadLifecycle(stateDir string) (Lifecycle, error) {
	var value Lifecycle
	raw, err := os.ReadFile(filepath.Join(stateDir, "lifecycle.json"))
	if err != nil {
		return value, err
	}
	if err = json.Unmarshal(raw, &value); err != nil {
		return Lifecycle{}, errors.New("invalid Dotway lifecycle state")
	}
	if value.Schema != 1 || !lifecycleStates[value.State] {
		return Lifecycle{}, errors.New("unsupported Dotway lifecycle state")
	}
	return value, nil
}

func WriteConnectionIntent(stateDir, desired string) error {
	if desired != "connected" && desired != "stopped" {
		return fmt.Errorf("invalid Dotway connection intent %q", desired)
	}
	return atomicWriteJSON(filepath.Join(stateDir, "connection-intent.json"), ConnectionIntent{
		Schema: 1, Desired: desired, UpdatedAt: time.Now().UTC(),
	}, 0o600)
}

func ReadConnectionIntent(stateDir string) (ConnectionIntent, error) {
	var value ConnectionIntent
	raw, err := os.ReadFile(filepath.Join(stateDir, "connection-intent.json"))
	if err != nil {
		return value, err
	}
	if err = json.Unmarshal(raw, &value); err != nil {
		return ConnectionIntent{}, errors.New("invalid Dotway connection intent")
	}
	if value.Schema != 1 || (value.Desired != "connected" && value.Desired != "stopped") {
		return ConnectionIntent{}, errors.New("unsupported Dotway connection intent")
	}
	return value, nil
}

// ConnectionWanted defaults to true for upgrades from versions that predate
// connection-intent.json. Once the user explicitly stops the Agent, that
// intent survives reboot/login until a later explicit Connect/Start action.
func ConnectionWanted(stateDir string) (bool, error) {
	intent, err := ReadConnectionIntent(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return intent.Desired == "connected", nil
}

func SavePairing(stateDir string, pair Pairing) error {
	if err := validatePairing(pair); err != nil {
		return err
	}
	if pair.ApprovalStatus != "pending" {
		if err := clearPendingEnrollment(stateDir); err != nil {
			return err
		}
	}
	return atomicWriteJSON(filepath.Join(stateDir, "pairing.json"), pair, 0o600)
}

func LoadPairing(stateDir string) (Pairing, error) {
	var pair Pairing
	raw, err := os.ReadFile(filepath.Join(stateDir, "pairing.json"))
	if err != nil {
		return pair, err
	}
	if err = json.Unmarshal(raw, &pair); err != nil {
		return Pairing{}, errors.New("invalid Dotway pairing cache")
	}
	if err = validatePairing(pair); err != nil {
		return Pairing{}, err
	}
	return pair, nil
}

func validatePairing(pair Pairing) error {
	if pair.Server == "" || pair.DeviceID == "" || pair.RequestID == "" {
		return errors.New("incomplete Dotway pairing cache")
	}
	if !strings.HasPrefix(pair.DeviceID, "pc") || len(pair.DeviceID) != 20 {
		return errors.New("invalid Dotway device ID")
	}
	switch pair.ApprovalStatus {
	case "", "pending", "verified", "approved", "rejected", "revoked", "expired":
	default:
		return errors.New("invalid Dotway approval status")
	}
	for _, field := range []string{pair.AuthContext, pair.OwnerBinding, pair.EnrollmentBinding} {
		if strings.ContainsAny(field, "\r\n\t") {
			return errors.New("invalid Dotway pairing binding")
		}
	}
	return nil
}

func clearAuthorization(stateDir string, resetIdentity bool, lifecycle, reason string) error {
	for _, name := range []string{"pairing.json", "background-ready.json", pendingEnrollmentFile, badgeLocaleFile} {
		if err := os.Remove(filepath.Join(stateDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if resetIdentity {
		for _, name := range []string{"identity.pem", "identity-binding.json"} {
			if err := os.Remove(filepath.Join(stateDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return WriteLifecycle(stateDir, lifecycle, map[string]any{"reason": reason})
}

func ClearAuthorization(stateDir string, resetIdentity bool) error {
	state := "logged_out"
	if resetIdentity {
		state = "not_enrolled"
	}
	return clearAuthorization(stateDir, resetIdentity, state, "explicit_unenroll")
}

// ClearProfile removes both the Gateway session and the local device identity,
// while preserving an explicit logged-out state for Desktop presentation. The
// next Connect action must therefore start a fresh enrollment.
func ClearProfile(stateDir string) error {
	return clearAuthorization(stateDir, true, "logged_out", "explicit_logout")
}

type MigrationResult struct {
	Migrated bool
	Source   string
	Files    []string
}

func MigrateLegacyState(newDir, legacyDir string) (MigrationResult, error) {
	return migrateLegacyState(newDir, legacyDir, "")
}

// MigrateLegacyStateForServer preserves a legacy device identity while only
// carrying gateway-specific pairing state when it belongs to the requested
// Dotway Gateway. This lets Dotway replace a legacy Agent without reusing a
// stale pairing from another environment or product endpoint.
func MigrateLegacyStateForServer(newDir, legacyDir, targetServer string) (MigrationResult, error) {
	return migrateLegacyState(newDir, legacyDir, targetServer)
}

func migrateLegacyState(newDir, legacyDir, targetServer string) (MigrationResult, error) {
	newDir, legacyDir = filepath.Clean(newDir), filepath.Clean(legacyDir)
	result := MigrationResult{Source: legacyDir}
	var targetOrigin string
	if strings.TrimSpace(targetServer) != "" {
		var err error
		targetOrigin, err = validateGatewayOrigin(targetServer)
		if err != nil {
			return result, err
		}
	}
	if newDir == legacyDir {
		return result, nil
	}
	if _, err := os.Stat(filepath.Join(newDir, "identity.pem")); err == nil {
		return result, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	if info, err := os.Stat(filepath.Join(legacyDir, "agent.lock")); err == nil && time.Since(info.ModTime()) < 2*time.Minute {
		return result, errors.New("legacy Agent appears active; stop it before migrating to Dotway")
	}
	if err := os.MkdirAll(newDir, 0o700); err != nil {
		return result, err
	}
	hashes := map[string]string{}
	skipped := map[string]string{}
	for _, name := range []string{"identity.pem", "pairing.json"} {
		source := filepath.Join(legacyDir, name)
		dest := filepath.Join(newDir, name)
		raw, err := os.ReadFile(source)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return result, err
		}
		if name == "pairing.json" && targetOrigin != "" {
			var pair Pairing
			if json.Unmarshal(raw, &pair) != nil || validatePairing(pair) != nil {
				skipped[name] = "invalid_legacy_pairing"
				continue
			}
			legacyOrigin, originErr := validateGatewayOrigin(pair.Server)
			if originErr != nil || legacyOrigin != targetOrigin {
				skipped[name] = "different_gateway"
				continue
			}
		}
		if err = writeExclusive(dest, raw, 0o600); err != nil {
			return result, err
		}
		sum := sha256.Sum256(raw)
		hashes[name] = hex.EncodeToString(sum[:])
		result.Files = append(result.Files, name)
	}
	if len(result.Files) == 0 {
		return result, nil
	}
	record := map[string]any{
		"schema": 1, "source": legacyDir, "migrated_at": time.Now().UTC(),
		"files": result.Files, "sha256": hashes,
		"rollback": "stop Dotway, remove copied files from the Dotway state directory, then restart the legacy Agent",
	}
	if len(skipped) != 0 {
		record["skipped"] = skipped
		record["target_gateway"] = targetOrigin
	}
	if err := atomicWriteJSON(filepath.Join(newDir, "migration.json"), record, 0o600); err != nil {
		return result, err
	}
	result.Migrated = true
	return result, nil
}

func writeExclusive(filename string, raw []byte, mode os.FileMode) error {
	f, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Write(raw); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return f.Chmod(mode)
}
