package tools

import (
	"context"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	E2EETransferCapability = "file-transfer-e2ee-v1"
	E2EETransferChunkSize  = 1 << 20
	defaultE2EEMaxBytes    = int64(8) << 30
	defaultE2EETempQuota   = int64(16) << 30
	defaultE2EEMaxSessions = 4
	defaultE2EEMinFree     = int64(512) << 20

	// e2eeSyncInterval spreads flushing over the transfer. Flushing gigabytes
	// only at commit can take longer than the Gateway waits for the answer.
	e2eeSyncInterval = int64(64) << 20
	// e2eeMaxLifetime bounds a transfer that keeps making progress.
	e2eeMaxLifetime = 24 * time.Hour
)

type TransferIdentity struct {
	DeviceID  string
	PublicKey string
	Sign      func(action string, fields ...string) (string, error)
}

type E2EETransferConfig struct {
	MaxBytes     int64
	TempQuota    int64
	MaxSessions  int
	MinFreeBytes int64
	Expiry       time.Duration
}

func DefaultE2EETransferConfig() E2EETransferConfig {
	return E2EETransferConfig{
		MaxBytes:     defaultE2EEMaxBytes,
		TempQuota:    defaultE2EETempQuota,
		MaxSessions:  defaultE2EEMaxSessions,
		MinFreeBytes: defaultE2EEMinFree,
		Expiry:       30 * time.Minute,
	}
}

func E2EETransferConfigFromEnv() (E2EETransferConfig, error) {
	cfg := DefaultE2EETransferConfig()
	parseInt64 := func(name string, dst *int64) error {
		raw := strings.TrimSpace(os.Getenv(name))
		if raw == "" {
			return nil
		}
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return fmt.Errorf("%s must be a positive integer", name)
		}
		*dst = value
		return nil
	}
	if err := parseInt64("DOTWAY_E2EE_TRANSFER_MAX_BYTES", &cfg.MaxBytes); err != nil {
		return cfg, err
	}
	if err := parseInt64("DOTWAY_E2EE_TRANSFER_TEMP_QUOTA_BYTES", &cfg.TempQuota); err != nil {
		return cfg, err
	}
	if err := parseInt64("DOTWAY_E2EE_TRANSFER_MIN_FREE_BYTES", &cfg.MinFreeBytes); err != nil {
		return cfg, err
	}
	if raw := strings.TrimSpace(os.Getenv("DOTWAY_E2EE_TRANSFER_MAX_SESSIONS")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			return cfg, errors.New("DOTWAY_E2EE_TRANSFER_MAX_SESSIONS must be an integer")
		}
		cfg.MaxSessions = value
	}
	if raw := strings.TrimSpace(os.Getenv("DOTWAY_E2EE_TRANSFER_EXPIRY_SECONDS")); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value <= 0 {
			return cfg, errors.New("DOTWAY_E2EE_TRANSFER_EXPIRY_SECONDS must be a positive integer")
		}
		cfg.Expiry = time.Duration(value) * time.Second
	}
	return cfg.normalized()
}

func (c E2EETransferConfig) normalized() (E2EETransferConfig, error) {
	if c.MaxBytes == 0 {
		c.MaxBytes = defaultE2EEMaxBytes
	}
	if c.TempQuota == 0 {
		c.TempQuota = defaultE2EETempQuota
	}
	if c.MaxSessions == 0 {
		c.MaxSessions = defaultE2EEMaxSessions
	}
	if c.Expiry == 0 {
		c.Expiry = 30 * time.Minute
	}
	if c.MaxBytes < E2EETransferChunkSize || c.TempQuota < c.MaxBytes || c.MinFreeBytes < 0 ||
		c.MaxSessions < 1 || c.MaxSessions > 32 || c.Expiry < time.Minute || c.Expiry > 24*time.Hour {
		return c, errors.New("invalid E2EE transfer resource policy")
	}
	return c, nil
}

type e2eeTransferFile struct {
	expiry      *time.Timer
	file        *os.File
	dir         *os.Root
	initial     os.FileInfo
	digest      hash.Hash
	private     *ecdh.PrivateKey
	aead        cipher.AEAD
	noncePrefix [4]byte
	temp        string
	record      string
	name        string
	sourceID    string
	targetID    string
	peerKey     string
	size        int64
	offset      int64
	sequence    uint64
	overwrite   bool
	finalSeen   bool
	pending     map[string]any
	unsynced    int64
	started     time.Time
}

type E2EETransfers struct {
	mu       sync.Mutex
	files    map[string]*e2eeTransferFile
	identity TransferIdentity
	config   E2EETransferConfig
	journal  string
	closed   bool
}

func NewE2EETransfers(identity TransferIdentity, config E2EETransferConfig) (*E2EETransfers, error) {
	if err := validateTransferIdentity(identity); err != nil {
		return nil, err
	}
	normalized, err := config.normalized()
	if err != nil {
		return nil, err
	}
	return &E2EETransfers{identity: identity, config: normalized, files: make(map[string]*e2eeTransferFile)}, nil
}

const e2eeTempPrefix = ".dotway-transfer-e2ee-"

// Recover makes staging survive a crash of the Agent. Every staged file is
// recorded in dir, by job, before it is created. Files recorded by a previous
// process are removed here: their keys are gone, so they can never complete,
// and they hold decrypted content. Call it before the first Handle, from the
// only process that uses dir.
func (t *E2EETransfers) Recover(dir string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.journal = dir // without the directory, new targets are refused
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var failed error
	for _, entry := range entries {
		if transferJobID(entry.Name()) {
			failed = errors.Join(failed, t.discardStaged(entry.Name()))
		}
	}
	return failed
}

func (t *E2EETransfers) discardStaged(job string) error {
	record := filepath.Join(t.journal, job)
	dir, err := os.ReadFile(record)
	if err != nil {
		return err
	}
	root, rel, err := scopedPath(filepath.Join(string(dir), e2eeTempPrefix+job))
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(rel); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Remove(record)
}

func validateTransferIdentity(identity TransferIdentity) error {
	if identity.Sign == nil || !deviceIDMatchesPublicKey(identity.DeviceID, identity.PublicKey) {
		return errors.New("E2EE transfer identity is not self-authenticating")
	}
	return nil
}

func deviceIDMatchesPublicKey(deviceID, publicKey string) bool {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(publicKey)
	if err != nil || len(raw) != ed25519.PublicKeySize || len(deviceID) != 20 || !strings.HasPrefix(deviceID, "pc") {
		return false
	}
	sum := sha256.Sum256(raw)
	return deviceID == "pc"+hex.EncodeToString(sum[:])[:18]
}

func (t *E2EETransfers) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	for key := range t.files {
		t.remove(key)
	}
}

func (t *E2EETransfers) remove(key string) {
	f := t.files[key]
	if f == nil {
		return
	}
	delete(t.files, key)
	if f.expiry != nil {
		f.expiry.Stop()
	}
	if f.file != nil {
		_ = f.file.Close()
	}
	if f.dir != nil {
		if f.temp != "" {
			info, err := f.dir.Lstat(f.temp)
			if err == nil && f.initial != nil && os.SameFile(f.initial, info) {
				err = f.dir.Remove(f.temp)
			}
			if f.record != "" && (err == nil || errors.Is(err, os.ErrNotExist)) {
				_ = os.Remove(f.record)
			}
		}
		_ = f.dir.Close()
	}
}

func (t *E2EETransfers) Handle(ctx context.Context, actor, job string, args map[string]any) (map[string]any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || ctx.Err() != nil || actor == "" || !transferJobID(job) {
		return nil, errors.New("invalid or expired E2EE transfer session")
	}
	op, _ := args["op"].(string)
	if op == "probe_e2ee" {
		return map[string]any{
			"capability":      E2EETransferCapability,
			"max_chunk_bytes": E2EETransferChunkSize,
			"max_size_bytes":  t.config.MaxBytes,
			"resume":          true,
			"cipher":          "ChaCha20-Poly1305",
			"kex":             "X25519",
			"identity":        "Ed25519-device-id-bound",
		}, nil
	}
	key := actor + "\x00" + job
	if op == "abort_e2ee" {
		t.remove(key)
		return map[string]any{"status": "aborted"}, nil
	}
	switch op {
	case "offer_e2ee":
		return t.offer(key, job, args)
	case "open_source_e2ee":
		return t.openSource(ctx, key, job, args)
	case "open_target_e2ee":
		return t.openTarget(ctx, key, job, args)
	case "read_e2ee", "ack_source_e2ee", "write_e2ee", "finish_source_e2ee", "finish_target_e2ee", "commit_e2ee", "resume_e2ee":
		f := t.files[key]
		if f == nil {
			return nil, errors.New("E2EE transfer session unavailable")
		}
		return t.step(ctx, key, job, f, op, args)
	default:
		return nil, errors.New("unknown E2EE transfer operation")
	}
}

func (t *E2EETransfers) capacity(additional int64) error {
	if additional < 0 || additional > t.config.MaxBytes {
		return errors.New("E2EE transfer exceeds configured job quota")
	}
	if len(t.files) >= t.config.MaxSessions {
		return errors.New("E2EE transfer concurrency quota reached")
	}
	var reserved int64
	for _, f := range t.files {
		if f.dir != nil {
			if f.size > t.config.TempQuota-reserved {
				return errors.New("E2EE transfer temporary quota exhausted")
			}
			reserved += f.size
		}
	}
	if additional > t.config.TempQuota-reserved {
		return errors.New("E2EE transfer temporary quota exhausted")
	}
	return nil
}

func (t *E2EETransfers) offer(key, job string, args map[string]any) (map[string]any, error) {
	if t.files[key] != nil {
		return nil, errors.New("E2EE transfer session already exists")
	}
	if err := t.capacity(0); err != nil {
		return nil, err
	}
	sourceID, _ := args["source_device_id"].(string)
	targetID, _ := args["target_device_id"].(string)
	if targetID != t.identity.DeviceID || sourceID == "" || sourceID == targetID {
		return nil, errors.New("E2EE offer target identity mismatch")
	}
	private, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	public := base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes())
	signature, err := t.identity.Sign("XFR-E2EE-V1", "target", job, sourceID, targetID, public)
	if err != nil {
		return nil, err
	}
	f := &e2eeTransferFile{private: private, sourceID: sourceID, targetID: targetID, digest: sha256.New()}
	t.files[key] = f
	t.armExpiry(key, f)
	return map[string]any{
		"capability":           E2EETransferCapability,
		"identity_public_key":  t.identity.PublicKey,
		"ephemeral_public_key": public,
		"ephemeral_signature":  signature,
	}, nil
}

func (t *E2EETransfers) openSource(ctx context.Context, key, job string, args map[string]any) (map[string]any, error) {
	if t.files[key] != nil {
		return nil, errors.New("E2EE transfer session already exists")
	}
	if err := t.capacity(0); err != nil {
		return nil, err
	}
	sourceID, _ := args["source_device_id"].(string)
	targetID, _ := args["target_device_id"].(string)
	if sourceID != t.identity.DeviceID || targetID == "" || sourceID == targetID {
		return nil, errors.New("E2EE source identity mismatch")
	}
	peerKey, _ := args["peer_identity_public_key"].(string)
	peerEphemeral, _ := args["peer_ephemeral_public_key"].(string)
	peerSignature, _ := args["peer_ephemeral_signature"].(string)
	if err := verifyPeerOffer("target", job, sourceID, targetID, peerKey, peerEphemeral, peerSignature); err != nil {
		return nil, err
	}
	path, _ := args["path"].(string)
	root, rel, err := scopedPath(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, info, err := openRegular(root, rel)
	if err != nil {
		return nil, err
	}
	if info.Size() < 0 || info.Size() > t.config.MaxBytes {
		_ = file.Close()
		return nil, errors.New("E2EE source exceeds configured job quota")
	}
	private, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	aead, noncePrefix, err := deriveTransferAEAD(private, peerEphemeral, job, sourceID, targetID)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	public := base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes())
	signature, err := t.identity.Sign("XFR-E2EE-V1", "source", job, sourceID, targetID, public)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	f := &e2eeTransferFile{
		file: file, initial: info, private: private, aead: aead, digest: sha256.New(),
		sourceID: sourceID, targetID: targetID, peerKey: peerKey, size: info.Size(), noncePrefix: noncePrefix,
	}
	t.files[key] = f
	t.armExpiry(key, f)
	return map[string]any{
		"capability":           E2EETransferCapability,
		"size":                 f.size,
		"identity_public_key":  t.identity.PublicKey,
		"ephemeral_public_key": public,
		"ephemeral_signature":  signature,
	}, nil
}

func (t *E2EETransfers) openTarget(ctx context.Context, key, job string, args map[string]any) (map[string]any, error) {
	f := t.files[key]
	if f == nil || f.private == nil || f.file != nil {
		return nil, errors.New("E2EE target offer unavailable")
	}
	sourceID, _ := args["source_device_id"].(string)
	targetID, _ := args["target_device_id"].(string)
	if sourceID != f.sourceID || targetID != f.targetID || targetID != t.identity.DeviceID {
		return nil, errors.New("E2EE target context mismatch")
	}
	peerKey, _ := args["peer_identity_public_key"].(string)
	peerEphemeral, _ := args["peer_ephemeral_public_key"].(string)
	peerSignature, _ := args["peer_ephemeral_signature"].(string)
	if err := verifyPeerOffer("source", job, sourceID, targetID, peerKey, peerEphemeral, peerSignature); err != nil {
		return nil, err
	}
	size, ok := integerArg(args["size"])
	if !ok || size < 0 || size > t.config.MaxBytes {
		return nil, errors.New("invalid E2EE target size")
	}
	if err := t.capacityForExistingTarget(f, size); err != nil {
		return nil, err
	}
	path, _ := args["path"].(string)
	root, rel, err := scopedPath(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := root.OpenRoot(filepath.Dir(rel))
	if err != nil {
		return nil, err
	}
	free, err := availableDiskBytes(dir.Name())
	if err != nil {
		_ = dir.Close()
		return nil, errors.New("E2EE target free-space admission unavailable")
	}
	required := uint64(size)
	minFree := uint64(t.config.MinFreeBytes)
	if required > ^uint64(0)-minFree || free < required+minFree {
		_ = dir.Close()
		return nil, errors.New("E2EE target disk admission rejected")
	}
	name := filepath.Base(rel)
	overwrite, _ := args["overwrite"].(bool)
	if err := checkTransferTarget(dir, name, overwrite); err != nil {
		_ = dir.Close()
		return nil, err
	}
	aead, noncePrefix, err := deriveTransferAEAD(f.private, peerEphemeral, job, sourceID, targetID)
	if err != nil {
		_ = dir.Close()
		return nil, err
	}
	temp := e2eeTempPrefix + job
	if t.journal != "" {
		record := filepath.Join(t.journal, job)
		out, err := os.OpenFile(record, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			_ = dir.Close()
			return nil, errors.New("E2EE target staging record unavailable")
		}
		_, writeErr := out.WriteString(dir.Name())
		if closeErr := out.Close(); writeErr != nil || closeErr != nil {
			_ = os.Remove(record)
			_ = dir.Close()
			return nil, errors.New("E2EE target staging record unavailable")
		}
		f.record = record
	}
	file, err := dir.OpenFile(temp, e2eeStageAccess|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		// No file belongs to this attempt. Leaving the record would cause
		// recovery to remove a pre-existing file after a name collision.
		if f.record != "" {
			_ = os.Remove(f.record)
			f.record = ""
		}
		_ = dir.Close()
		return nil, err
	}
	f.initial, err = file.Stat()
	if err != nil {
		_ = file.Close()
		if removeErr := dir.Remove(temp); removeErr == nil && f.record != "" {
			_ = os.Remove(f.record)
		}
		_ = dir.Close()
		return nil, err
	}
	f.file, f.dir, f.temp, f.name, f.size, f.overwrite, f.aead, f.peerKey, f.noncePrefix = file, dir, temp, name, size, overwrite, aead, peerKey, noncePrefix
	f.digest = sha256.New()
	return map[string]any{"offset": f.offset, "sequence": f.sequence}, nil
}

func (t *E2EETransfers) capacityForExistingTarget(current *e2eeTransferFile, size int64) error {
	if size < 0 || size > t.config.MaxBytes {
		return errors.New("E2EE transfer exceeds configured job quota")
	}
	var reserved int64
	for _, f := range t.files {
		if f == current || f.dir == nil {
			continue
		}
		if f.size > t.config.TempQuota-reserved {
			return errors.New("E2EE transfer temporary quota exhausted")
		}
		reserved += f.size
	}
	if size > t.config.TempQuota-reserved {
		return errors.New("E2EE transfer temporary quota exhausted")
	}
	return nil
}

// progressed restarts the expiry after an accepted record: the configured time
// limits how long a transfer may stall, not how large a file can be.
func (t *E2EETransfers) progressed(f *e2eeTransferFile) {
	if f.expiry != nil && time.Since(f.started) < e2eeMaxLifetime {
		f.expiry.Reset(t.config.Expiry)
	}
}

func (t *E2EETransfers) armExpiry(key string, f *e2eeTransferFile) {
	f.started = time.Now()
	f.expiry = time.AfterFunc(t.config.Expiry, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.files[key] == f {
			t.remove(key)
		}
	})
}

func verifyPeerOffer(role, job, sourceID, targetID, publicKey, ephemeral, signature string) error {
	expectedID := targetID
	if role == "source" {
		expectedID = sourceID
	}
	if !deviceIDMatchesPublicKey(expectedID, publicKey) {
		return errors.New("E2EE peer identity key does not match device ID")
	}
	pub, err := base64.RawURLEncoding.Strict().DecodeString(publicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("invalid E2EE peer identity key")
	}
	eph, err := base64.RawURLEncoding.Strict().DecodeString(ephemeral)
	if err != nil || len(eph) != 32 {
		return errors.New("invalid E2EE peer ephemeral key")
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("invalid E2EE peer signature")
	}
	message := strings.Join([]string{"DOTB-V3-XFR-E2EE-V1", role, job, sourceID, targetID, ephemeral}, "\n")
	if !ed25519.Verify(ed25519.PublicKey(pub), []byte(message), sig) {
		return errors.New("E2EE peer ephemeral signature mismatch")
	}
	return nil
}

func deriveTransferAEAD(private *ecdh.PrivateKey, peerEncoded, job, sourceID, targetID string) (cipher.AEAD, [4]byte, error) {
	var prefix [4]byte
	raw, err := base64.RawURLEncoding.Strict().DecodeString(peerEncoded)
	if err != nil || len(raw) != 32 {
		return nil, prefix, errors.New("invalid X25519 peer key")
	}
	peer, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return nil, prefix, errors.New("invalid X25519 peer key")
	}
	shared, err := private.ECDH(peer)
	if err != nil {
		return nil, prefix, errors.New("X25519 key agreement failed")
	}
	context := "dotway-xfr-e2ee-v1|" + job + "|" + sourceID + "|" + targetID
	key, err := hkdf.Key(sha256.New, shared, nil, context+"|data", chacha20poly1305.KeySize)
	if err != nil {
		return nil, prefix, err
	}
	noncePrefix, err := hkdf.Key(sha256.New, shared, nil, context+"|nonce-prefix", len(prefix))
	if err != nil {
		return nil, prefix, err
	}
	copy(prefix[:], noncePrefix)
	aead, err := chacha20poly1305.New(key)
	return aead, prefix, err
}

func integerArg(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case uint64:
		if n > uint64(^uint64(0)>>1) {
			return 0, false
		}
		return int64(n), true
	case int:
		return int64(n), true
	case float64:
		if n < 0 || n > float64(int64(^uint64(0)>>1)) || n != float64(int64(n)) {
			return 0, false
		}
		return int64(n), true
	case json.Number:
		value, err := strconv.ParseInt(string(n), 10, 64)
		return value, err == nil
	default:
		return 0, false
	}
}

func (t *E2EETransfers) step(ctx context.Context, key, job string, f *e2eeTransferFile, op string, args map[string]any) (map[string]any, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	switch op {
	case "resume_e2ee":
		result := map[string]any{"offset": f.offset, "sequence": f.sequence, "size": f.size, "peer_identity_public_key": f.peerKey}
		if f.pending != nil {
			result["pending_record"] = f.pending
		}
		return result, nil
	case "ack_source_e2ee":
		if f.dir != nil || f.pending == nil {
			return nil, errors.New("no E2EE source record awaiting acknowledgement")
		}
		offset, ok := integerArg(args["offset"])
		sequence, seqOK := uintArg(args["sequence"])
		if !ok || !seqOK || offset != f.offset || sequence != f.sequence {
			return nil, errors.New("E2EE source acknowledgement mismatch")
		}
		f.pending = nil
		t.progressed(f)
		return map[string]any{"offset": f.offset, "sequence": f.sequence}, nil
	case "read_e2ee":
		if f.dir != nil || f.file == nil || f.aead == nil {
			return nil, errors.New("E2EE transfer direction mismatch")
		}
		if f.pending != nil {
			return nil, errors.New("E2EE source record awaits acknowledgement")
		}
		offset, ok := integerArg(args["offset"])
		sequence, seqOK := uintArg(args["sequence"])
		if !ok || !seqOK || offset != f.offset || sequence != f.sequence {
			return nil, errors.New("unexpected E2EE source checkpoint")
		}
		n := min(int64(E2EETransferChunkSize), f.size-f.offset)
		if n <= 0 {
			return nil, errors.New("E2EE source exhausted")
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(f.file, buf); err != nil {
			return nil, err
		}
		aad := e2eeAAD(job, f.sourceID, f.targetID, sequence, offset, len(buf), false)
		ciphertext := f.aead.Seal(nil, e2eeNonce(f.noncePrefix, sequence), buf, aad)
		_, _ = f.digest.Write(buf)
		f.offset += int64(len(buf))
		f.sequence++
		record := map[string]any{
			"sequence": sequence, "offset": offset, "plain_len": len(buf),
			"ciphertext": base64.RawURLEncoding.EncodeToString(ciphertext),
		}
		f.pending = record
		return record, nil
	case "write_e2ee":
		if f.dir == nil || f.file == nil || f.aead == nil {
			return nil, errors.New("E2EE transfer direction mismatch")
		}
		offset, ok := integerArg(args["offset"])
		sequence, seqOK := uintArg(args["sequence"])
		plainLen, lenOK := integerArg(args["plain_len"])
		encoded, _ := args["ciphertext"].(string)
		if !ok || !seqOK || !lenOK || offset != f.offset || sequence != f.sequence ||
			plainLen < 1 || plainLen > E2EETransferChunkSize || plainLen > f.size-f.offset {
			return nil, errors.New("unexpected E2EE target checkpoint")
		}
		ciphertext, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
		if err != nil || len(ciphertext) != int(plainLen)+f.aead.Overhead() {
			return nil, errors.New("invalid E2EE ciphertext record")
		}
		aad := e2eeAAD(job, f.sourceID, f.targetID, sequence, offset, int(plainLen), false)
		plain, err := f.aead.Open(nil, e2eeNonce(f.noncePrefix, sequence), ciphertext, aad)
		if err != nil {
			return nil, errors.New("E2EE record authentication failed")
		}
		if _, err := f.file.Write(plain); err != nil {
			t.remove(key)
			return nil, err
		}
		_, _ = f.digest.Write(plain)
		f.offset += int64(len(plain))
		f.sequence++
		if f.unsynced += int64(len(plain)); f.unsynced >= e2eeSyncInterval {
			if err := f.file.Sync(); err != nil {
				t.remove(key)
				return nil, err
			}
			f.unsynced = 0
		}
		t.progressed(f)
		return map[string]any{"offset": f.offset, "sequence": f.sequence}, nil
	case "finish_source_e2ee":
		if f.dir != nil || f.offset != f.size || f.file == nil || f.pending != nil {
			return nil, errors.New("incomplete E2EE source")
		}
		info, err := f.file.Stat()
		if err != nil || info.Size() != f.initial.Size() || !info.ModTime().Equal(f.initial.ModTime()) {
			return nil, errors.New("source changed during E2EE transfer")
		}
		meta, _ := json.Marshal(map[string]any{"size": f.size, "sha256": hex.EncodeToString(f.digest.Sum(nil))})
		aad := e2eeAAD(job, f.sourceID, f.targetID, f.sequence, f.offset, len(meta), true)
		ciphertext := f.aead.Seal(nil, e2eeNonce(f.noncePrefix, f.sequence), meta, aad)
		result := map[string]any{
			"sequence": f.sequence, "offset": f.offset, "plain_len": len(meta),
			"ciphertext": base64.RawURLEncoding.EncodeToString(ciphertext),
		}
		t.remove(key)
		return result, nil
	case "finish_target_e2ee":
		if f.dir == nil || f.offset != f.size || f.file == nil || f.finalSeen {
			return nil, errors.New("incomplete E2EE target")
		}
		offset, ok := integerArg(args["offset"])
		sequence, seqOK := uintArg(args["sequence"])
		plainLen, lenOK := integerArg(args["plain_len"])
		encoded, _ := args["ciphertext"].(string)
		if !ok || !seqOK || !lenOK || offset != f.offset || sequence != f.sequence || plainLen < 1 || plainLen > 4096 {
			return nil, errors.New("invalid E2EE final checkpoint")
		}
		ciphertext, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
		if err != nil || len(ciphertext) != int(plainLen)+f.aead.Overhead() {
			return nil, errors.New("invalid E2EE final record")
		}
		aad := e2eeAAD(job, f.sourceID, f.targetID, sequence, offset, int(plainLen), true)
		plain, err := f.aead.Open(nil, e2eeNonce(f.noncePrefix, sequence), ciphertext, aad)
		if err != nil {
			return nil, errors.New("E2EE final authentication failed")
		}
		var meta struct {
			Size   int64  `json:"size"`
			SHA256 string `json:"sha256"`
		}
		if json.Unmarshal(plain, &meta) != nil || meta.Size != f.size || meta.SHA256 != hex.EncodeToString(f.digest.Sum(nil)) {
			return nil, errors.New("E2EE final integrity mismatch")
		}
		f.sequence++
		f.finalSeen = true
		return map[string]any{"verified": true, "bytes": f.size}, nil
	case "commit_e2ee":
		if !f.finalSeen || f.dir == nil || f.file == nil {
			return nil, errors.New("E2EE target is not verified")
		}
		if err := f.commit(ctx); err != nil {
			t.remove(key)
			return nil, err
		}
		size := f.size
		t.remove(key)
		return map[string]any{"bytes": size, "published": true}, nil
	default:
		return nil, errors.New("unsupported E2EE transfer step")
	}
}

func uintArg(v any) (uint64, bool) {
	n, ok := integerArg(v)
	return uint64(n), ok && n >= 0
}

func e2eeAAD(job, sourceID, targetID string, sequence uint64, offset int64, plainLen int, final bool) []byte {
	return []byte(strings.Join([]string{
		E2EETransferCapability,
		job,
		sourceID,
		targetID,
		strconv.FormatUint(sequence, 10),
		strconv.FormatInt(offset, 10),
		strconv.Itoa(plainLen),
		strconv.FormatBool(final),
	}, "\n"))
}

func e2eeNonce(prefix [4]byte, sequence uint64) []byte {
	nonce := make([]byte, chacha20poly1305.NonceSize)
	copy(nonce[:4], prefix[:])
	binary.BigEndian.PutUint64(nonce[4:], sequence)
	return nonce
}

func (f *e2eeTransferFile) commit(ctx context.Context) error {
	if err := f.file.Sync(); err != nil {
		return err
	}
	unlock := lockFile(filepath.Join(f.dir.Name(), f.name))
	defer unlock()
	if err := f.verifyStaged(ctx); err != nil {
		return err
	}
	named, err := f.dir.Lstat(f.temp)
	if err != nil || !named.Mode().IsRegular() || !os.SameFile(f.initial, named) || named.Size() != f.size {
		return errors.New("E2EE staging file changed")
	}
	if err := f.file.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !f.overwrite {
		return f.dir.Link(f.temp, f.name)
	}
	if err := checkTransferTarget(f.dir, f.name, true); err != nil {
		return err
	}
	return f.dir.Rename(f.temp, f.name)
}

func E2EEIdentityFromEd25519(deviceID string, private ed25519.PrivateKey) TransferIdentity {
	public := private.Public().(ed25519.PublicKey)
	publicEncoded := base64.RawURLEncoding.EncodeToString(public)
	return TransferIdentity{
		DeviceID:  deviceID,
		PublicKey: publicEncoded,
		Sign: func(action string, fields ...string) (string, error) {
			for _, field := range fields {
				if strings.ContainsAny(field, "\r\n") {
					return "", fmt.Errorf("invalid signed field")
				}
			}
			message := strings.Join(append([]string{"DOTB-V3-" + action}, fields...), "\n")
			return base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, []byte(message))), nil
		},
	}
}
