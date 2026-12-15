package tools

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestReliabilityVariableReadAndTerminalCleanup(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "source"), filepath.Join(dir, "target")
	data := bytes.Repeat([]byte{0, 1, 2, 3}, 400000)
	if err := os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}
	const job = "fedcba9876543210fedcba9876543210"
	var source, target FileTransfers
	defer source.Close()
	defer target.Close()
	call := func(f *FileTransfers, args map[string]any) map[string]any {
		t.Helper()
		v, err := f.Handle(t.Context(), "owner", job, args)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if call(&source, map[string]any{"op": "probe"})["variable_read_chunk"] != true {
		t.Fatal("variable read not advertised")
	}
	call(&source, map[string]any{"op": "open_source", "path": src})
	call(&target, map[string]any{"op": "open_target", "path": dst, "size": float64(len(data))})
	if _, err := source.Handle(t.Context(), "owner", job, map[string]any{"op": "read", "offset": float64(0), "max_bytes": float64(TransferChunkSize + 1)}); err == nil {
		t.Fatal("oversized read allowed")
	}
	const limit = 512 << 10
	for off := 0; off < len(data); {
		raw := call(&source, map[string]any{"op": "read", "offset": float64(off), "max_bytes": float64(limit)})["data"].([]byte)
		if len(raw) != min(limit, len(data)-off) {
			t.Fatal("invalid read size")
		}
		call(&target, map[string]any{"op": "write", "offset": float64(off), "data": base64.StdEncoding.EncodeToString(raw)})
		off += len(raw)
	}
	digest := call(&source, map[string]any{"op": "finish_source", "offset": float64(len(data))})["sha256"].(string)
	want := sha256.Sum256(data)
	if digest != hex.EncodeToString(want[:]) || len(source.files) != 0 {
		t.Fatal("source terminal cleanup or digest failed")
	}
	call(&target, map[string]any{"op": "commit", "offset": float64(len(data)), "sha256": digest})
	if len(target.files) != 0 {
		t.Fatal("target handle retained")
	}
	if _, err := os.Lstat(filepath.Join(dir, ".dotway-transfer-"+job)); !os.IsNotExist(err) {
		t.Fatalf("temporary file retained: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("published content mismatch")
	}
}
