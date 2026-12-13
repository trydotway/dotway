package tools

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestFileTransferPublishesOnlyAfterDigestAndNoClobber(t *testing.T) {
	dir := t.TempDir()
	sourcePath, targetPath := filepath.Join(dir, "source"), filepath.Join(dir, "target")
	data := bytes.Repeat([]byte{0xff, 0, 'Z'}, TransferChunkSize/2)
	if err := os.WriteFile(sourcePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	var source, target FileTransfers
	defer source.Close()
	defer target.Close()
	const job = "0123456789abcdef0123456789abcdef"
	call := func(transfers *FileTransfers, args map[string]any) map[string]any {
		t.Helper()
		out, err := transfers.Handle(t.Context(), "owner", job, args)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	probe := call(&source, map[string]any{"op": "probe"})
	if probe["max_chunk_bytes"] != TransferChunkSize || probe["max_size_bytes"] != TransferSizeLimit {
		t.Fatalf("transfer capability negotiation missing limits: %#v", probe)
	}
	feed := func() string {
		t.Helper()
		call(&source, map[string]any{"op": "open_source", "path": sourcePath})
		call(&target, map[string]any{"op": "open_target", "path": targetPath, "size": float64(len(data))})
		for offset := 0; offset < len(data); {
			raw := call(&source, map[string]any{"op": "read", "offset": float64(offset)})["data"].([]byte)
			call(&target, map[string]any{"op": "write", "offset": float64(offset), "data": base64.StdEncoding.EncodeToString(raw)})
			offset += len(raw)
		}
		return call(&source, map[string]any{"op": "finish_source", "offset": float64(len(data))})["sha256"].(string)
	}
	digest := feed()
	commit := map[string]any{"op": "commit", "offset": float64(len(data)), "sha256": "bad digest"}
	if _, err := target.Handle(t.Context(), "owner", job, commit); err == nil {
		t.Fatal("corrupt transfer accepted")
	}
	if _, err := os.Lstat(targetPath); !os.IsNotExist(err) {
		t.Fatalf("failed verification published target: %v", err)
	}
	commit["sha256"] = digest
	if err := os.WriteFile(targetPath, []byte("already here"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := target.Handle(t.Context(), "owner", job, commit); err == nil {
		t.Fatal("concurrent target creation was overwritten")
	}
	original, err := os.ReadFile(targetPath)
	if err != nil || string(original) != "already here" {
		t.Fatalf("target changed: %q %v", original, err)
	}
	call(&source, map[string]any{"op": "abort"})
	call(&target, map[string]any{"op": "abort"})
	if err := os.Remove(targetPath); err != nil {
		t.Fatal(err)
	}
	commit["sha256"] = feed()
	call(&target, commit)
	f, err := os.Open(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, f)
	if err != nil || n != int64(len(data)) || hex.EncodeToString(hash.Sum(nil)) != digest {
		t.Fatalf("committed file size or digest differs: %d %v", n, err)
	}
}
