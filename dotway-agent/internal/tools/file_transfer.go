package tools

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	// Four MiB keeps the base64 JSON request/response comfortably below the
	// 8 MiB local engine body limit while reducing cross-device transfer round
	// trips by 16x compared with the original 256 KiB chunk.
	TransferChunkSize = 4 << 20
	TransferSizeLimit = 128 << 20
)

type transferFile struct {
	expiry       *time.Timer
	file         *os.File
	dir          *os.Root
	initial      os.FileInfo
	digest       hash.Hash
	temp, name   string
	size, offset int64
	overwrite    bool
}

// FileTransfers owns pinned file handles for one authenticated Agent connection.
type FileTransfers struct {
	mu     sync.Mutex
	files  map[string]*transferFile
	closed bool
}

func (t *FileTransfers) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	for key := range t.files {
		t.remove(key)
	}
}

func (t *FileTransfers) remove(key string) {
	f := t.files[key]
	if f == nil {
		return
	}
	delete(t.files, key)
	if f.expiry != nil {
		f.expiry.Stop()
	}
	_ = f.file.Close()
	if f.dir != nil {
		if f.temp != "" {
			_ = f.dir.Remove(f.temp)
		}
		_ = f.dir.Close()
	}
}

func (t *FileTransfers) Handle(ctx context.Context, actor, job string, args map[string]any) (map[string]any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || ctx.Err() != nil || actor == "" || !transferJobID(job) {
		return nil, errors.New("invalid or expired transfer session")
	}
	key := actor + "\x00" + job
	op, _ := args["op"].(string)
	if op == "probe" {
		return map[string]any{"capability": "file-transfer-v1", "max_chunk_bytes": TransferChunkSize, "max_size_bytes": TransferSizeLimit, "variable_read_chunk": true}, nil
	}
	if op == "abort" {
		t.remove(key)
		return map[string]any{}, nil
	}
	f := t.files[key]
	switch op {
	case "open_source", "open_target":
		if f != nil || len(t.files) >= 8 {
			return nil, errors.New("transfer sessions busy")
		}
		path, _ := args["path"].(string)
		if !filepath.IsAbs(path) || len(path) > 8192 {
			return nil, errors.New("transfer requires an absolute local path")
		}
		if op == "open_source" {
			var err error
			f, err = openTransferSource(path)
			if err != nil {
				return nil, err
			}
		} else {
			size, ok := args["size"].(float64)
			if !ok || size < 0 || size > TransferSizeLimit || size != float64(int64(size)) {
				return nil, errors.New("invalid transfer size")
			}
			overwrite, _ := args["overwrite"].(bool)
			var err error
			f, err = openTransferTarget(path, job, int64(size), overwrite)
			if err != nil {
				return nil, err
			}
		}
		if t.files == nil {
			t.files = make(map[string]*transferFile)
		}
		t.files[key] = f
		f.expiry = time.AfterFunc(11*time.Minute, func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.files[key] == f {
				t.remove(key)
			}
		})
		return map[string]any{"size": f.size}, nil
	case "read", "write", "finish_source", "commit":
		if f == nil {
			return nil, errors.New("transfer session unavailable")
		}
		result, err := f.step(ctx, op, args)
		// Release handles immediately after a confirmed terminal operation.
		if err == nil && (op == "finish_source" || op == "commit") {
			t.remove(key)
		}
		return result, err
	default:
		return nil, errors.New("unknown transfer operation")
	}
}

func transferJobID(job string) bool {
	if len(job) != 32 {
		return false
	}
	_, err := hex.DecodeString(job)
	return err == nil
}

func openTransferSource(path string) (*transferFile, error) {
	root, rel, err := scopedPath(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, info, err := openRegular(root, rel)
	if err != nil {
		return nil, err
	}
	if info.Size() > TransferSizeLimit {
		_ = f.Close()
		return nil, errors.New("source file exceeds transfer size limit")
	}
	return &transferFile{file: f, initial: info, size: info.Size(), digest: sha256.New()}, nil
}

func openTransferTarget(path, job string, size int64, overwrite bool) (*transferFile, error) {
	root, rel, err := scopedPath(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := root.OpenRoot(filepath.Dir(rel))
	if err != nil {
		return nil, err
	}
	name := filepath.Base(rel)
	if err := checkTransferTarget(dir, name, overwrite); err != nil {
		_ = dir.Close()
		return nil, err
	}
	temp := ".dotway-transfer-" + job
	f, err := dir.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		_ = dir.Close()
		return nil, err
	}
	return &transferFile{file: f, dir: dir, temp: temp, name: name, size: size, overwrite: overwrite, digest: sha256.New()}, nil
}

func checkTransferTarget(dir *os.Root, name string, overwrite bool) error {
	info, err := dir.Lstat(name)
	switch {
	case os.IsNotExist(err):
		return nil
	case err != nil:
		return err
	case !overwrite:
		return os.ErrExist
	case !info.Mode().IsRegular():
		return errors.New("target must be a regular file")
	default:
		return nil
	}
}

func (f *transferFile) step(ctx context.Context, op string, args map[string]any) (map[string]any, error) {
	if (op == "read" || op == "finish_source") != (f.dir == nil) {
		return nil, errors.New("transfer direction mismatch")
	}
	offset, ok := args["offset"].(float64)
	if !ok || offset != float64(f.offset) {
		return nil, errors.New("unexpected transfer offset")
	}
	switch op {
	case "read":
		limit := int64(TransferChunkSize)
		if value, exists := args["max_bytes"]; exists {
			requested, ok := value.(float64)
			if !ok || requested < 1 || requested > TransferChunkSize || requested != float64(int64(requested)) {
				return nil, errors.New("invalid transfer read limit")
			}
			limit = int64(requested)
		}
		n := min(f.size-f.offset, limit)
		if n <= 0 {
			return nil, errors.New("transfer source exhausted")
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(f.file, buf); err != nil {
			return nil, err
		}
		f.consume(buf)
		return map[string]any{"data": buf}, nil
	case "write":
		data, _ := args["data"].(string)
		if len(data) > (TransferChunkSize+2)/3*4 {
			return nil, errors.New("transfer chunk too large")
		}
		buf, err := base64.StdEncoding.DecodeString(data)
		if err != nil || len(buf) == 0 || len(buf) > TransferChunkSize || int64(len(buf)) > f.size-f.offset {
			return nil, errors.New("invalid transfer chunk")
		}
		if _, err := f.file.Write(buf); err != nil {
			return nil, err
		}
		f.consume(buf)
		return map[string]any{"offset": f.offset}, nil
	}
	if f.offset != f.size {
		return nil, errors.New("incomplete transfer")
	}
	digest := hex.EncodeToString(f.digest.Sum(nil))
	if op == "finish_source" {
		info, err := f.file.Stat()
		if err != nil || info.Size() != f.initial.Size() || !info.ModTime().Equal(f.initial.ModTime()) {
			return nil, errors.New("source changed during transfer")
		}
		return map[string]any{"sha256": digest}, nil
	}
	if supplied, _ := args["sha256"].(string); supplied != digest {
		return nil, errors.New("transfer digest mismatch")
	}
	if err := f.commit(ctx); err != nil {
		return nil, err
	}
	return map[string]any{"sha256": digest}, nil
}

func (f *transferFile) consume(buf []byte) {
	f.offset += int64(len(buf))
	_, _ = f.digest.Write(buf)
}

func (f *transferFile) commit(ctx context.Context) error {
	if err := f.file.Sync(); err != nil {
		return err
	}
	if err := f.file.Close(); err != nil {
		return err
	}
	unlock := lockFile(filepath.Join(f.dir.Name(), f.name))
	defer unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !f.overwrite {
		// Atomic publication with no replacement, even if another process
		// creates the target immediately before the commit.
		return f.dir.Link(f.temp, f.name)
	}
	if err := checkTransferTarget(f.dir, f.name, true); err != nil {
		return err
	}
	return f.dir.Rename(f.temp, f.name)
}
