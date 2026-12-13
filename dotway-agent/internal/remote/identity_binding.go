package remote

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// Legacy Agent hashes the base64url public-key text. Native Go originally
// hashed the raw key. Both IDs are cryptographically derived from the same
// key; a pairing or migration record can never nominate an unrelated ID.
func legacyDeviceID(publicKey string) string {
	sum := sha256.Sum256([]byte(publicKey))
	return "pc" + hex.EncodeToString(sum[:])[:18]
}

type identityBinding struct {
	Schema      int    `json:"schema"`
	DeviceID    string `json:"device_id"`
	Fingerprint string `json:"public_key_sha256"`
}

func bindIdentity(stateDir string, identity Identity, fingerprint string) (Identity, error) {
	nativeID, legacyID := identity.DeviceID, legacyDeviceID(identity.PublicKey)
	path := filepath.Join(stateDir, "identity-binding.json")
	var binding identityBinding
	raw, err := os.ReadFile(path)
	hasBinding := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Identity{}, err
	}
	if hasBinding {
		if json.Unmarshal(raw, &binding) != nil || binding.Schema != 1 ||
			binding.Fingerprint != fingerprint ||
			(binding.DeviceID != nativeID && binding.DeviceID != legacyID) {
			return Identity{}, ErrIdentityMismatch
		}
		identity.DeviceID = binding.DeviceID
	}
	pair, err := LoadPairing(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return identity, nil
	}
	if err != nil || (pair.DeviceID != nativeID && pair.DeviceID != legacyID) ||
		(hasBinding && pair.DeviceID != binding.DeviceID) {
		return Identity{}, ErrIdentityMismatch
	}
	identity.DeviceID = pair.DeviceID
	if !hasBinding {
		binding = identityBinding{Schema: 1, DeviceID: identity.DeviceID, Fingerprint: fingerprint}
		if err = atomicWriteJSON(path, binding, 0o600); err != nil {
			return Identity{}, err
		}
	}
	return identity, nil
}
