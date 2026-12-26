package tools

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func testE2EEIdentity(t *testing.T) TransferIdentity {
	t.Helper()
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(pub)
	id := "pc" + hex.EncodeToString(sum[:])[:18]
	return E2EEIdentityFromEd25519(id, private)
}

func e2eeCall(t *testing.T, transfers *E2EETransfers, actor, job string, args map[string]any) map[string]any {
	t.Helper()
	out, err := transfers.Handle(t.Context(), actor, job, args)
	if err != nil {
		t.Fatalf("%s failed: %v", args["op"], err)
	}
	return out
}

func runE2EETransfer(t *testing.T, dir string, size int64, source, target *E2EETransfers, sourceID, targetID string) {
	t.Helper()
	const actor = "owner"
	const job = "0123456789abcdef0123456789abcdef"
	src := filepath.Join(dir, "source.bin")
	dst := filepath.Join(dir, "target.bin")
	if err := os.WriteFile(src, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(src, size); err != nil {
		t.Fatal(err)
	}

	offer := e2eeCall(t, target, actor, job, map[string]any{
		"op": "offer_e2ee", "source_device_id": sourceID, "target_device_id": targetID,
	})
	opened := e2eeCall(t, source, actor, job, map[string]any{
		"op": "open_source_e2ee", "path": src,
		"source_device_id": sourceID, "target_device_id": targetID,
		"peer_identity_public_key":  offer["identity_public_key"],
		"peer_ephemeral_public_key": offer["ephemeral_public_key"],
		"peer_ephemeral_signature":  offer["ephemeral_signature"],
	})
	if opened["size"] != size {
		t.Fatalf("source size=%v want=%d", opened["size"], size)
	}
	e2eeCall(t, target, actor, job, map[string]any{
		"op": "open_target_e2ee", "path": dst, "size": size,
		"source_device_id": sourceID, "target_device_id": targetID,
		"peer_identity_public_key":  opened["identity_public_key"],
		"peer_ephemeral_public_key": opened["ephemeral_public_key"],
		"peer_ephemeral_signature":  opened["ephemeral_signature"],
	})

	var offset int64
	var sequence uint64
	resumeChecked := false
	for offset < size {
		record := e2eeCall(t, source, actor, job, map[string]any{
			"op": "read_e2ee", "offset": offset, "sequence": int64(sequence),
		})
		e2eeCall(t, target, actor, job, map[string]any{
			"op": "write_e2ee", "offset": record["offset"], "sequence": record["sequence"],
			"plain_len": record["plain_len"], "ciphertext": record["ciphertext"],
		})
		offset += int64(record["plain_len"].(int))
		sequence++
		e2eeCall(t, source, actor, job, map[string]any{
			"op": "ack_source_e2ee", "offset": offset, "sequence": int64(sequence),
		})
		if !resumeChecked && offset >= size/2 {
			srcCheckpoint := e2eeCall(t, source, actor, job, map[string]any{"op": "resume_e2ee"})
			dstCheckpoint := e2eeCall(t, target, actor, job, map[string]any{"op": "resume_e2ee"})
			if srcCheckpoint["offset"] != offset || dstCheckpoint["offset"] != offset ||
				srcCheckpoint["sequence"] != sequence || dstCheckpoint["sequence"] != sequence {
				t.Fatalf("resume checkpoint mismatch source=%#v target=%#v", srcCheckpoint, dstCheckpoint)
			}
			resumeChecked = true
		}
	}
	final := e2eeCall(t, source, actor, job, map[string]any{
		"op": "finish_source_e2ee", "offset": offset, "sequence": int64(sequence),
	})
	verified := e2eeCall(t, target, actor, job, map[string]any{
		"op": "finish_target_e2ee", "offset": final["offset"], "sequence": final["sequence"],
		"plain_len": final["plain_len"], "ciphertext": final["ciphertext"],
	})
	if verified["verified"] != true || verified["bytes"] != size {
		t.Fatalf("final verification=%#v", verified)
	}
	e2eeCall(t, target, actor, job, map[string]any{"op": "commit_e2ee"})

	info, err := os.Stat(dst)
	if err != nil || info.Size() != size {
		t.Fatalf("published size=%v err=%v", info, err)
	}
	got, err := sha256File(dst)
	if err != nil {
		t.Fatal(err)
	}
	want, err := sha256File(src)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("published digest=%s want=%s", got, want)
	}
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 4<<20)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func TestE2EETransferIdentityTamperReplayAndAtomicPublish(t *testing.T) {
	sourceIdentity := testE2EEIdentity(t)
	targetIdentity := testE2EEIdentity(t)
	source, err := NewE2EETransfers(sourceIdentity, DefaultE2EETransferConfig())
	if err != nil {
		t.Fatal(err)
	}
	target, err := NewE2EETransfers(targetIdentity, DefaultE2EETransferConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	defer target.Close()

	const actor = "owner"
	const job = "fedcba9876543210fedcba9876543210"
	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	dst := filepath.Join(dir, "target")
	data := bytes.Repeat([]byte("synthetic-e2ee-record-"), 200000)
	if err := os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}

	offer := e2eeCall(t, target, actor, job, map[string]any{
		"op": "offer_e2ee", "source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
	})
	wrongIdentity := testE2EEIdentity(t)
	if _, err := source.Handle(t.Context(), actor, job, map[string]any{
		"op": "open_source_e2ee", "path": src,
		"source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
		"peer_identity_public_key":  wrongIdentity.PublicKey,
		"peer_ephemeral_public_key": offer["ephemeral_public_key"],
		"peer_ephemeral_signature":  offer["ephemeral_signature"],
	}); err == nil {
		t.Fatal("wrong recipient identity key accepted")
	}

	opened := e2eeCall(t, source, actor, job, map[string]any{
		"op": "open_source_e2ee", "path": src,
		"source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
		"peer_identity_public_key":  offer["identity_public_key"],
		"peer_ephemeral_public_key": offer["ephemeral_public_key"],
		"peer_ephemeral_signature":  offer["ephemeral_signature"],
	})
	e2eeCall(t, target, actor, job, map[string]any{
		"op": "open_target_e2ee", "path": dst, "size": int64(len(data)),
		"source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
		"peer_identity_public_key":  opened["identity_public_key"],
		"peer_ephemeral_public_key": opened["ephemeral_public_key"],
		"peer_ephemeral_signature":  opened["ephemeral_signature"],
	})
	first := e2eeCall(t, source, actor, job, map[string]any{"op": "read_e2ee", "offset": int64(0), "sequence": int64(0)})
	tampered := first["ciphertext"].(string)
	raw, _ := base64.RawURLEncoding.DecodeString(tampered)
	raw[len(raw)/2] ^= 0x80
	if _, err := target.Handle(t.Context(), actor, job, map[string]any{
		"op": "write_e2ee", "offset": int64(0), "sequence": int64(0), "plain_len": first["plain_len"],
		"ciphertext": base64.RawURLEncoding.EncodeToString(raw),
	}); err == nil {
		t.Fatal("tampered ciphertext accepted")
	}
	e2eeCall(t, target, actor, job, map[string]any{
		"op": "write_e2ee", "offset": int64(0), "sequence": int64(0), "plain_len": first["plain_len"], "ciphertext": first["ciphertext"],
	})
	e2eeCall(t, source, actor, job, map[string]any{"op": "ack_source_e2ee", "offset": int64(first["plain_len"].(int)), "sequence": int64(1)})
	if _, err := target.Handle(t.Context(), actor, job, map[string]any{
		"op": "write_e2ee", "offset": int64(0), "sequence": int64(0), "plain_len": first["plain_len"], "ciphertext": first["ciphertext"],
	}); err == nil {
		t.Fatal("replayed record accepted")
	}
	e2eeCall(t, source, actor, job, map[string]any{"op": "abort_e2ee"})
	e2eeCall(t, target, actor, job, map[string]any{"op": "abort_e2ee"})
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Fatalf("aborted transfer published destination: %v", err)
	}
}

func TestE2EETransferConfigurableQuotaHasNo128MiBProtocolCeiling(t *testing.T) {
	identity := testE2EEIdentity(t)
	cfg := DefaultE2EETransferConfig()
	if cfg.MaxBytes <= 128<<20 {
		t.Fatalf("new E2EE default max=%d still has legacy 128 MiB ceiling", cfg.MaxBytes)
	}
	cfg.MaxBytes = 64 << 20
	cfg.TempQuota = 128 << 20
	transfer, err := NewE2EETransfers(identity, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer transfer.Close()
	probe := e2eeCall(t, transfer, "owner", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", map[string]any{"op": "probe_e2ee"})
	if probe["max_size_bytes"] != int64(64<<20) {
		t.Fatalf("configured quota not advertised: %#v", probe)
	}
}

func TestE2EETransferLargeSynthetic(t *testing.T) {
	if os.Getenv("DOTWAY_TEST_E2EE_LARGE") != "1" {
		t.Skip("set DOTWAY_TEST_E2EE_LARGE=1 for the isolated 1 GiB+ qualification")
	}
	root := os.Getenv("DOTWAY_TEST_E2EE_LARGE_DIR")
	if root == "" {
		t.Fatal("DOTWAY_TEST_E2EE_LARGE_DIR is required")
	}
	dir, err := os.MkdirTemp(root, "spec011-e2ee-large-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	for _, size := range []int64{1 << 30, (1 << 30) + (1 << 20)} {
		t.Run(hex.EncodeToString([]byte{byte(size >> 20)}), func(t *testing.T) {
			caseDir := filepath.Join(dir, "case-"+strconv.FormatInt(size, 10))
			if err := os.Mkdir(caseDir, 0700); err != nil {
				t.Fatal(err)
			}
			sourceIdentity := testE2EEIdentity(t)
			targetIdentity := testE2EEIdentity(t)
			cfg := DefaultE2EETransferConfig()
			source, err := NewE2EETransfers(sourceIdentity, cfg)
			if err != nil {
				t.Fatal(err)
			}
			target, err := NewE2EETransfers(targetIdentity, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			defer target.Close()
			runE2EETransfer(t, caseDir, size, source, target, sourceIdentity.DeviceID, targetIdentity.DeviceID)
		})
	}
}

func TestE2EETransferRejectsRelativePathAndTargetSymlink(t *testing.T) {
	sourceIdentity := testE2EEIdentity(t)
	targetIdentity := testE2EEIdentity(t)
	source, err := NewE2EETransfers(sourceIdentity, DefaultE2EETransferConfig())
	if err != nil {
		t.Fatal(err)
	}
	target, err := NewE2EETransfers(targetIdentity, DefaultE2EETransferConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	defer target.Close()

	const actor = "owner"
	const job = "11111111111111111111111111111111"
	if _, err := source.Handle(t.Context(), actor, job, map[string]any{
		"op": "open_source_e2ee", "path": "relative.bin",
		"source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
	}); err == nil {
		t.Fatal("relative source path accepted")
	}

	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	dst := filepath.Join(dir, "target")
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(src, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, dst); err != nil {
		t.Fatal(err)
	}

	offer := e2eeCall(t, target, actor, job, map[string]any{
		"op": "offer_e2ee", "source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
	})
	opened := e2eeCall(t, source, actor, job, map[string]any{
		"op": "open_source_e2ee", "path": src,
		"source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
		"peer_identity_public_key":  offer["identity_public_key"],
		"peer_ephemeral_public_key": offer["ephemeral_public_key"],
		"peer_ephemeral_signature":  offer["ephemeral_signature"],
	})
	if _, err := target.Handle(t.Context(), actor, job, map[string]any{
		"op": "open_target_e2ee", "path": dst, "size": int64(len("synthetic")),
		"source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
		"peer_identity_public_key":  opened["identity_public_key"],
		"peer_ephemeral_public_key": opened["ephemeral_public_key"],
		"peer_ephemeral_signature":  opened["ephemeral_signature"],
	}); err == nil {
		t.Fatal("symlink target accepted")
	}
	got, err := os.ReadFile(victim)
	if err != nil || string(got) != "keep" {
		t.Fatalf("symlink victim changed: %q %v", got, err)
	}
}

func TestE2EETransferRejectsSourceMutationBeforeFinalization(t *testing.T) {
	sourceIdentity := testE2EEIdentity(t)
	targetIdentity := testE2EEIdentity(t)
	source, _ := NewE2EETransfers(sourceIdentity, DefaultE2EETransferConfig())
	target, _ := NewE2EETransfers(targetIdentity, DefaultE2EETransferConfig())
	defer source.Close()
	defer target.Close()

	const actor = "owner"
	const job = "22222222222222222222222222222222"
	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	dst := filepath.Join(dir, "target")
	data := bytes.Repeat([]byte("A"), 128<<10)
	if err := os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}

	offer := e2eeCall(t, target, actor, job, map[string]any{
		"op": "offer_e2ee", "source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
	})
	opened := e2eeCall(t, source, actor, job, map[string]any{
		"op": "open_source_e2ee", "path": src,
		"source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
		"peer_identity_public_key":  offer["identity_public_key"],
		"peer_ephemeral_public_key": offer["ephemeral_public_key"],
		"peer_ephemeral_signature":  offer["ephemeral_signature"],
	})
	e2eeCall(t, target, actor, job, map[string]any{
		"op": "open_target_e2ee", "path": dst, "size": int64(len(data)),
		"source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
		"peer_identity_public_key":  opened["identity_public_key"],
		"peer_ephemeral_public_key": opened["ephemeral_public_key"],
		"peer_ephemeral_signature":  opened["ephemeral_signature"],
	})
	record := e2eeCall(t, source, actor, job, map[string]any{"op": "read_e2ee", "offset": int64(0), "sequence": int64(0)})
	e2eeCall(t, target, actor, job, map[string]any{
		"op": "write_e2ee", "offset": record["offset"], "sequence": record["sequence"],
		"plain_len": record["plain_len"], "ciphertext": record["ciphertext"],
	})
	e2eeCall(t, source, actor, job, map[string]any{
		"op": "ack_source_e2ee", "offset": int64(len(data)), "sequence": int64(1),
	})
	info, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(src, info.ModTime().Add(-time.Hour), info.ModTime().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Handle(t.Context(), actor, job, map[string]any{
		"op": "finish_source_e2ee", "offset": int64(len(data)), "sequence": int64(1),
	}); err == nil {
		t.Fatal("mutated source finalized")
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Fatalf("source mutation published target: %v", err)
	}
}

func TestE2EETransferEnforcesJobQuotaAndDiskReserve(t *testing.T) {
	sourceIdentity := testE2EEIdentity(t)
	targetIdentity := testE2EEIdentity(t)
	cfg := DefaultE2EETransferConfig()
	cfg.MaxBytes = 1 << 20
	cfg.TempQuota = 2 << 20
	cfg.MinFreeBytes = 0
	source, err := NewE2EETransfers(sourceIdentity, cfg)
	if err != nil {
		t.Fatal(err)
	}
	target, err := NewE2EETransfers(targetIdentity, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	defer target.Close()

	dir := t.TempDir()
	tooLarge := filepath.Join(dir, "too-large")
	if err := os.WriteFile(tooLarge, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(tooLarge, (1<<20)+1); err != nil {
		t.Fatal(err)
	}
	const actor = "owner"
	const job = "33333333333333333333333333333333"
	offer := e2eeCall(t, target, actor, job, map[string]any{
		"op": "offer_e2ee", "source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
	})
	if _, err := source.Handle(t.Context(), actor, job, map[string]any{
		"op": "open_source_e2ee", "path": tooLarge,
		"source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
		"peer_identity_public_key":  offer["identity_public_key"],
		"peer_ephemeral_public_key": offer["ephemeral_public_key"],
		"peer_ephemeral_signature":  offer["ephemeral_signature"],
	}); err == nil {
		t.Fatal("per-job byte quota not enforced")
	}

	// A deliberately impossible free-space reserve must reject before temp creation.
	const job2 = "44444444444444444444444444444444"
	small := filepath.Join(dir, "small")
	if err := os.WriteFile(small, []byte("small"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg2 := DefaultE2EETransferConfig()
	cfg2.MinFreeBytes = int64(^uint64(0) >> 1)
	source2, _ := NewE2EETransfers(sourceIdentity, cfg2)
	target2, _ := NewE2EETransfers(targetIdentity, cfg2)
	defer source2.Close()
	defer target2.Close()
	offer2 := e2eeCall(t, target2, actor, job2, map[string]any{
		"op": "offer_e2ee", "source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
	})
	opened2 := e2eeCall(t, source2, actor, job2, map[string]any{
		"op": "open_source_e2ee", "path": small,
		"source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
		"peer_identity_public_key":  offer2["identity_public_key"],
		"peer_ephemeral_public_key": offer2["ephemeral_public_key"],
		"peer_ephemeral_signature":  offer2["ephemeral_signature"],
	})
	dst := filepath.Join(dir, "disk-rejected")
	if _, err := target2.Handle(t.Context(), actor, job2, map[string]any{
		"op": "open_target_e2ee", "path": dst, "size": int64(len("small")),
		"source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
		"peer_identity_public_key":  opened2["identity_public_key"],
		"peer_ephemeral_public_key": opened2["ephemeral_public_key"],
		"peer_ephemeral_signature":  opened2["ephemeral_signature"],
	}); err == nil {
		t.Fatal("impossible disk reserve accepted")
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Fatalf("disk admission created target: %v", err)
	}
}

// A transfer longer than the expiry must finish while it makes progress, and
// must still be dropped with its temporary file once it stalls.
func TestE2EETransferExpiryLimitsStallsNotDuration(t *testing.T) {
	const actor, job = "owner", "0123456789abcdef0123456789abcdef"
	dir := t.TempDir()
	sourceIdentity, targetIdentity := testE2EEIdentity(t), testE2EEIdentity(t)
	open := func(identity TransferIdentity) *E2EETransfers {
		transfers, err := NewE2EETransfers(identity, DefaultE2EETransferConfig())
		if err != nil {
			t.Fatal(err)
		}
		transfers.config.Expiry = 300 * time.Millisecond
		t.Cleanup(transfers.Close)
		return transfers
	}
	source, target := open(sourceIdentity), open(targetIdentity)
	src, dst := filepath.Join(dir, "source.bin"), filepath.Join(dir, "target.bin")
	const records = 8
	if err := os.WriteFile(src, bytes.Repeat([]byte("dotway"), records*E2EETransferChunkSize/6+1)[:records*E2EETransferChunkSize], 0600); err != nil {
		t.Fatal(err)
	}
	ids := map[string]any{"source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID}
	with := func(fields map[string]any) map[string]any {
		for k, v := range ids {
			fields[k] = v
		}
		return fields
	}
	peer := func(fields, offer map[string]any) map[string]any {
		fields["peer_identity_public_key"] = offer["identity_public_key"]
		fields["peer_ephemeral_public_key"] = offer["ephemeral_public_key"]
		fields["peer_ephemeral_signature"] = offer["ephemeral_signature"]
		return with(fields)
	}
	offer := e2eeCall(t, target, actor, job, with(map[string]any{"op": "offer_e2ee"}))
	opened := e2eeCall(t, source, actor, job, peer(map[string]any{"op": "open_source_e2ee", "path": src}, offer))
	e2eeCall(t, target, actor, job, peer(map[string]any{"op": "open_target_e2ee", "path": dst, "size": opened["size"]}, opened))
	started := time.Now()
	var offset int64
	for sequence := int64(0); sequence < records; sequence++ {
		time.Sleep(100 * time.Millisecond)
		record := e2eeCall(t, source, actor, job, map[string]any{"op": "read_e2ee", "offset": offset, "sequence": sequence})
		record["op"] = "write_e2ee"
		e2eeCall(t, target, actor, job, record)
		offset += int64(record["plain_len"].(int))
		e2eeCall(t, source, actor, job, map[string]any{"op": "ack_source_e2ee", "offset": offset, "sequence": sequence + 1})
	}
	if time.Since(started) <= 2*target.config.Expiry {
		t.Fatal("fixture did not outlast the expiry")
	}
	time.Sleep(3 * target.config.Expiry)
	if _, err := target.Handle(t.Context(), actor, job, map[string]any{"op": "resume_e2ee"}); err == nil {
		t.Fatal("stalled transfer did not expire")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expired transfer left files behind: %v err=%v", entries, err)
	}
}

// A target Agent that dies in the middle of a transfer must not leave the
// decrypted part behind after it starts again.
func TestE2EETransferCrashLeavesNoPlaintext(t *testing.T) {
	const actor, job = "owner", "0123456789abcdef0123456789abcdef"
	dir, state := t.TempDir(), t.TempDir()
	journal := filepath.Join(state, "e2ee-staging")
	sourceIdentity, targetIdentity := testE2EEIdentity(t), testE2EEIdentity(t)
	open := func(identity TransferIdentity) *E2EETransfers {
		transfers, err := NewE2EETransfers(identity, DefaultE2EETransferConfig())
		if err != nil {
			t.Fatal(err)
		}
		return transfers
	}
	src, dst := filepath.Join(dir, "source.bin"), filepath.Join(dir, "target.bin")
	if err := os.WriteFile(src, []byte("synthetic secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("prior file"), 0600); err != nil {
		t.Fatal(err)
	}
	stage := func(target *E2EETransfers, dst string) *E2EETransfers {
		t.Helper()
		source := open(sourceIdentity)
		t.Cleanup(source.Close)
		fields := func(op, path string, peer map[string]any) map[string]any {
			return map[string]any{
				"op": op, "path": path, "size": peer["size"], "overwrite": true,
				"source_device_id": sourceIdentity.DeviceID, "target_device_id": targetIdentity.DeviceID,
				"peer_identity_public_key":  peer["identity_public_key"],
				"peer_ephemeral_public_key": peer["ephemeral_public_key"],
				"peer_ephemeral_signature":  peer["ephemeral_signature"],
			}
		}
		offer := e2eeCall(t, target, actor, job, fields("offer_e2ee", "", map[string]any{}))
		opened := e2eeCall(t, source, actor, job, fields("open_source_e2ee", src, offer))
		e2eeCall(t, target, actor, job, fields("open_target_e2ee", dst, opened))
		record := e2eeCall(t, source, actor, job, map[string]any{"op": "read_e2ee", "offset": int64(0), "sequence": int64(0)})
		record["op"] = "write_e2ee"
		e2eeCall(t, target, actor, job, record)
		e2eeCall(t, source, actor, job, map[string]any{"op": "ack_source_e2ee", "offset": opened["size"], "sequence": int64(1)})
		return source
	}
	count := func(path string) int {
		t.Helper()
		entries, err := os.ReadDir(path)
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}

	crashed := open(targetIdentity)
	if err := crashed.Recover(journal); err != nil {
		t.Fatal(err)
	}
	stage(crashed, dst)
	if count(dir) != 3 || count(journal) != 1 {
		t.Fatalf("staged files=%d records=%d", count(dir), count(journal))
	}
	// The process is gone: only its open file handle is released.
	crashed.files[actor+"\x00"+job].expiry.Stop()
	_ = crashed.files[actor+"\x00"+job].file.Close()
	_ = crashed.files[actor+"\x00"+job].dir.Close()

	restarted := open(targetIdentity)
	t.Cleanup(restarted.Close)
	if err := restarted.Recover(journal); err != nil {
		t.Fatal(err)
	}
	prior, err := os.ReadFile(dst)
	if count(dir) != 2 || count(journal) != 0 || err != nil || string(prior) != "prior file" {
		t.Fatalf("after restart: files=%d records=%d prior=%q err=%v", count(dir), count(journal), prior, err)
	}
	if _, err := restarted.Handle(t.Context(), actor, job, map[string]any{"op": "resume_e2ee"}); err == nil {
		t.Fatal("a transfer without its keys was resumed")
	}
	// The same job can start again, and a finished one leaves no record.
	source := stage(restarted, dst)
	final := e2eeCall(t, source, actor, job, map[string]any{"op": "finish_source_e2ee"})
	final["op"] = "finish_target_e2ee"
	e2eeCall(t, restarted, actor, job, final)
	e2eeCall(t, restarted, actor, job, map[string]any{"op": "commit_e2ee"})
	got, err := os.ReadFile(dst)
	if count(dir) != 2 || count(journal) != 0 || err != nil || string(got) != "synthetic secret" {
		t.Fatalf("after commit: files=%d records=%d content=%q err=%v", count(dir), count(journal), got, err)
	}
}
