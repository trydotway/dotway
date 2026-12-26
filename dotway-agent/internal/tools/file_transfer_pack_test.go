package tools

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
)

func TestPackedTransfer(t *testing.T) {
	random := make([]byte, 700_000)
	for i := range random {
		random[i] = byte(rand.Uint32())
	}
	text := bytes.Repeat([]byte("Dotway copies files between computers.\r\n"), 40_000)
	for name, data := range map[string][]byte{"text": text, "random": random, "both": append(bytes.Clone(text), random...), "one byte": {7}, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			from, to := filepath.Join(dir, "from"), filepath.Join(dir, "to")
			if err := os.WriteFile(from, data, 0o600); err != nil {
				t.Fatal(err)
			}
			var source, target FileTransfers
			defer source.Close()
			defer target.Close()
			call := func(f *FileTransfers, args map[string]any) map[string]any {
				t.Helper()
				result, err := f.Handle(t.Context(), "owner", "0123456789abcdef0123456789abcdef", args)
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			if encodings := call(&source, map[string]any{"op": "probe"})["encodings"].([]string); len(encodings) != 1 || encodings[0] != "deflate" {
				t.Fatal(encodings)
			}
			call(&source, map[string]any{"op": "open_source", "path": from})
			call(&target, map[string]any{"op": "open_target", "path": to, "size": float64(len(data))})
			sent := 0
			for offset := int64(0); offset < int64(len(data)); {
				chunk := call(&source, map[string]any{"op": "read", "offset": float64(offset), "max_bytes": float64(512 << 10), "encoding": "deflate"})
				sent += len(chunk["data"].([]byte))
				plain := chunk["plain_bytes"].(int64)
				chunk["op"], chunk["offset"], chunk["plain_bytes"] = "write", float64(offset), float64(plain)
				offset += plain
				if got := call(&target, chunk)["offset"]; got != offset {
					t.Fatalf("offset %v, want %d", got, offset)
				}
			}
			if sent > len(data) || name == "text" && sent > len(data)/20 {
				t.Errorf("sent %d of %d bytes", sent, len(data))
			}
			digest := call(&source, map[string]any{"op": "finish_source", "offset": float64(len(data))})["sha256"]
			call(&target, map[string]any{"op": "commit", "offset": float64(len(data)), "sha256": digest})
			if got, err := os.ReadFile(to); err != nil || !bytes.Equal(got, data) {
				t.Fatalf("%d bytes: %v", len(got), err)
			}
		})
	}
}

func TestPackedChunkIsNotTrusted(t *testing.T) {
	pack := func(plain []byte) []byte {
		var packed bytes.Buffer
		w, _ := flate.NewWriter(&packed, flate.BestCompression)
		w.Write(plain)
		w.Close()
		return packed.Bytes()
	}
	bomb := pack(make([]byte, 64<<20))
	good := pack(make([]byte, 1000))
	const room = 4096
	for name, args := range map[string]map[string]any{
		"unpacks to more than it says": {"data": bomb, "encoding": "deflate", "plain_bytes": float64(room)},
		"unpacks to less":              {"data": good, "encoding": "deflate", "plain_bytes": 1001.0},
		"more than the file lacks":     {"data": bomb, "encoding": "deflate", "plain_bytes": float64(64 << 20)},
		"no length":                    {"data": good, "encoding": "deflate"},
		"half a byte":                  {"data": good, "encoding": "deflate", "plain_bytes": 999.5},
		"cut off":                      {"data": good[:len(good)-2], "encoding": "deflate", "plain_bytes": 1000.0},
		"something behind it":          {"data": append(bytes.Clone(good), 1), "encoding": "deflate", "plain_bytes": 1000.0},
		"not packed at all":            {"data": []byte("\xff\xff\xff"), "encoding": "deflate", "plain_bytes": 3.0},
		"another encoding":             {"data": good, "encoding": "br", "plain_bytes": 1000.0},
		"plain, too long":              {"data": make([]byte, room+1)},
		"plain, empty":                 {"data": []byte{}},
		"no data":                      {},
		"no base64":                    {"data": "%%%"},
	} {
		if chunk, err := readTransferChunk(args, room); err == nil {
			t.Errorf("%s: %d bytes were accepted", name, len(chunk))
		}
	}
	for name, args := range map[string]map[string]any{
		"packed":           {"data": good, "encoding": "deflate", "plain_bytes": 1000.0},
		"packed in base64": {"data": base64.StdEncoding.EncodeToString(good), "encoding": "deflate", "plain_bytes": 1000.0},
		"plain":            {"data": make([]byte, 1000), "encoding": ""},
		"plain in base64":  {"data": base64.StdEncoding.EncodeToString(make([]byte, 1000))},
	} {
		if chunk, err := readTransferChunk(args, room); err != nil || !bytes.Equal(chunk, make([]byte, 1000)) {
			t.Errorf("%s: %d bytes, %v", name, len(chunk), err)
		}
	}
}
