package tools

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"dotway.dev/agent/internal/engine"
)

const checkpointManifestLimit = 64 * 1024

var checkpointIDPattern = regexp.MustCompile(`^cp_[a-f0-9]{32}$`)

type checkpointStore struct {
	stateDir string
}

type checkpointMeta struct {
	ID        string    `json:"checkpoint_id"`
	Path      string    `json:"path"`
	Snapshot  string    `json:"snapshot"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type checkpointRecord struct {
	Metadata checkpointMeta `json:"metadata"`
	Target   string         `json:"target"`
	Mode     os.FileMode    `json:"mode"`
	Digest   string         `json:"sha256"`
}

func (s checkpointStore) register(r *engine.Registry) {
	_ = r.Register("checkpoint_file", s.create)
	_ = r.Register("checkpoint_inspect", s.inspect)
	_ = r.Register("checkpoint_restore", s.restore)
}

func (s checkpointStore) open(create bool) (*os.Root, error) {
	if create {
		if err := os.MkdirAll(s.stateDir, 0o700); err != nil {
			return nil, err
		}
	}
	state, err := os.OpenRoot(s.stateDir)
	if err != nil {
		return nil, err
	}
	defer state.Close()

	const dirname = "checkpoints"
	if create {
		if err := state.Mkdir(dirname, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := state.Lstat(dirname)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0) {
		return nil, errors.New("checkpoint storage requires a private directory")
	}
	root, err := state.OpenRoot(dirname)
	if err != nil {
		return nil, err
	}
	actual, err := root.Stat(".")
	if err != nil || !os.SameFile(info, actual) {
		root.Close()
		return nil, errors.New("checkpoint storage directory changed")
	}
	return root, nil
}

func (s checkpointStore) create(ctx context.Context, args map[string]any) (any, error) {
	path, err := strArg(args, "path")
	if err != nil {
		return nil, err
	}
	retention, err := strictPositiveInt(args, "retention_hours", 168)
	if err != nil || retention > 720 {
		return nil, errors.New("retention_hours must be an integer between 1 and 720")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	root, rel, err := scopedPath(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	target := filepath.Join(root.Name(), rel)
	unlock := lockFile(target)
	defer unlock()

	source, info, err := openRegular(root, rel)
	if err != nil {
		return nil, err
	}
	defer source.Close()

	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	id := "cp_" + hex.EncodeToString(nonce[:])
	now := time.Now().UTC()
	meta := checkpointMeta{
		ID: id, Path: path, Snapshot: id + ".zip",
		CreatedAt: now, ExpiresAt: now.Add(time.Duration(retention) * time.Hour),
	}
	storage, err := s.open(true)
	if err != nil {
		return nil, err
	}
	defer storage.Close()

	err = writeSiblingAtomic(ctx, storage, meta.Snapshot, 0o600, func(w io.Writer) error {
		z := zip.NewWriter(w)
		payload, err := z.CreateHeader(&zip.FileHeader{Name: "snapshot", Method: zip.Store})
		if err != nil {
			return err
		}
		digest := sha256.New()
		n, err := io.Copy(io.MultiWriter(payload, digest), checkpointReader{ctx, io.LimitReader(source, info.Size())})
		if err != nil {
			return err
		}
		after, err := source.Stat()
		if err != nil {
			return err
		}
		if n != info.Size() || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) || after.Mode() != info.Mode() {
			return errors.New("source file changed while creating checkpoint")
		}
		manifest, err := z.Create("metadata.json")
		if err != nil {
			return err
		}
		record := checkpointRecord{Metadata: meta, Target: target, Mode: info.Mode().Perm(), Digest: hex.EncodeToString(digest.Sum(nil))}
		if err := json.NewEncoder(manifest).Encode(record); err != nil {
			return err
		}
		return z.Close()
	})
	if err != nil {
		return nil, err
	}
	return textResult(fmt.Sprintf("checkpoint_id: %s\npath: %s\ncreated_at: %s\nexpires_at: %s", id, path, now.Format(time.RFC3339), meta.ExpiresAt.Format(time.RFC3339))), nil
}

func (s checkpointStore) inspect(ctx context.Context, args map[string]any) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	record, _, file, err := s.read(args)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	root, _, err := record.openTarget()
	if err != nil {
		return nil, err
	}
	root.Close()
	raw, err := json.MarshalIndent(record.Metadata, "", "  ")
	if err != nil {
		return nil, err
	}
	return textResult(string(raw)), nil
}

func (s checkpointStore) restore(ctx context.Context, args map[string]any) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	record, payload, file, err := s.read(args)
	if err != nil {
		return nil, fmt.Errorf("checkpoint restore failed: %w", err)
	}
	defer file.Close()

	if !time.Now().Before(record.Metadata.ExpiresAt) {
		return nil, errors.New("checkpoint restore failed: checkpoint expired")
	}
	unlock := lockFile(record.Target)
	defer unlock()
	root, rel, err := record.openTarget()
	if err != nil {
		return nil, fmt.Errorf("checkpoint restore failed: %w", err)
	}
	defer root.Close()

	if info, err := root.Lstat(rel); err == nil {
		if !info.Mode().IsRegular() {
			return nil, errors.New("checkpoint restore failed: target is not a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("checkpoint restore failed: %w", err)
	}
	err = writeSiblingAtomic(ctx, root, rel, record.Mode, func(w io.Writer) error {
		data, err := payload.Open()
		if err != nil {
			return err
		}
		defer data.Close()
		digest := sha256.New()
		if _, err := io.Copy(io.MultiWriter(w, digest), checkpointReader{ctx, data}); err != nil {
			return err
		}
		if hex.EncodeToString(digest.Sum(nil)) != record.Digest {
			return errors.New("checkpoint integrity check failed")
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("checkpoint restore failed: %w", err)
	}
	return textResult(fmt.Sprintf("Restored checkpoint %s to %s", record.Metadata.ID, record.Metadata.Path)), nil
}

func (s checkpointStore) read(args map[string]any) (checkpointRecord, *zip.File, *os.File, error) {
	id, err := strArg(args, "checkpoint_id")
	if err != nil {
		return checkpointRecord{}, nil, nil, err
	}
	if !checkpointIDPattern.MatchString(id) {
		return checkpointRecord{}, nil, nil, errors.New("invalid checkpoint_id")
	}
	root, err := s.open(false)
	if errors.Is(err, os.ErrNotExist) {
		return checkpointRecord{}, nil, nil, errors.New("checkpoint not found")
	}
	if err != nil {
		return checkpointRecord{}, nil, nil, err
	}
	defer root.Close()
	name := id + ".zip"
	file, info, err := openRegular(root, name)
	if errors.Is(err, os.ErrNotExist) {
		return checkpointRecord{}, nil, nil, errors.New("checkpoint not found")
	}
	if err != nil {
		return checkpointRecord{}, nil, nil, err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		file.Close()
		return checkpointRecord{}, nil, nil, errors.New("checkpoint archive requires private permissions")
	}
	record, payload, err := parseCheckpoint(file, info.Size(), id)
	if err != nil {
		file.Close()
		return checkpointRecord{}, nil, nil, fmt.Errorf("checkpoint integrity check failed: %w", err)
	}
	return record, payload, file, nil
}

func parseCheckpoint(file *os.File, size int64, id string) (checkpointRecord, *zip.File, error) {
	z, err := zip.NewReader(file, size)
	if err != nil {
		return checkpointRecord{}, nil, err
	}
	if len(z.File) != 2 || z.File[0].Name != "snapshot" || z.File[0].Method != zip.Store || z.File[1].Name != "metadata.json" {
		return checkpointRecord{}, nil, errors.New("invalid checkpoint entries")
	}
	manifest, err := z.File[1].Open()
	if err != nil {
		return checkpointRecord{}, nil, err
	}
	defer manifest.Close()
	raw, err := io.ReadAll(io.LimitReader(manifest, checkpointManifestLimit+1))
	if err != nil {
		return checkpointRecord{}, nil, err
	}
	if len(raw) > checkpointManifestLimit {
		return checkpointRecord{}, nil, errors.New("checkpoint metadata exceeds size limit")
	}
	var record checkpointRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return checkpointRecord{}, nil, err
	}
	meta := record.Metadata
	digest, err := hex.DecodeString(record.Digest)
	if err != nil || len(digest) != sha256.Size || meta.ID != id || meta.Snapshot != id+".zip" ||
		meta.Path == "" || !filepath.IsAbs(record.Target) || record.Mode != record.Mode.Perm() ||
		meta.CreatedAt.IsZero() || !meta.ExpiresAt.After(meta.CreatedAt) || meta.ExpiresAt.Sub(meta.CreatedAt) > 720*time.Hour {
		return checkpointRecord{}, nil, errors.New("invalid checkpoint metadata")
	}
	return record, z.File[0], nil
}

func (record checkpointRecord) openTarget() (*os.Root, string, error) {
	root, rel, err := scopedPath(record.Target)
	if err != nil {
		return nil, "", err
	}
	resolved := filepath.Join(root.Name(), rel)
	same := resolved == record.Target
	if runtime.GOOS == "windows" {
		same = strings.EqualFold(resolved, record.Target)
	}
	if !same {
		root.Close()
		return nil, "", errors.New("checkpoint target no longer resolves to the original path")
	}
	return root, rel, nil
}

type checkpointReader struct {
	ctx context.Context
	src io.Reader
}

func (r checkpointReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}

func openRegular(root *os.Root, path string) (*os.File, os.FileInfo, error) {
	before, err := root.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, nil, errors.New("path must be a regular file")
	}

	f, err := root.OpenFile(path, os.O_RDONLY|nonblockingRead, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(before, info) {
		f.Close()
		return nil, nil, errors.New("regular file changed while opening")
	}
	return f, info, nil
}
