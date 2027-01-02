//go:build linux && !android

package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestQAStageReadback(t *testing.T) {
	for _, tc := range []string{"changed bytes", "cancel", "short read", "unchanged", "late write", "append", "renamed", "permissions"} {
		t.Run(tc, func(t *testing.T) {
			dir, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			fd, err := dir.OpenFile("stage", e2eeStageAccess|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer fd.Close()
			data := bytes.Repeat([]byte("r2"), 155555)
			f := &e2eeTransferFile{file: fd, dir: dir, name: "received", temp: "stage", digest: sha256.New(), size: int64(len(data)), offset: int64(len(data)), overwrite: true}
			f.digest.Write(data)
			if tc == "changed bytes" {
				data[len(data)-1] ^= 1
			}
			if _, err = fd.Write(data); err != nil {
				t.Fatal(err)
			}
			if f.initial, err = fd.Stat(); err != nil {
				t.Fatal(err)
			}
			if err = dir.WriteFile(f.name, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch tc {
			case "cancel":
				cancel()
			case "append":
				_, err = fd.Write([]byte("!"))
			case "short read":
				err = fd.Truncate(1)
			case "permissions":
				err = fd.Chmod(0644)
			case "renamed":
				if err = dir.Rename(f.temp, "prior"); err == nil {
					err = dir.WriteFile(f.temp, data, 0600)
				}
			case "late write":
				if err = f.verifyStaged(ctx); err == nil {
					_, err = fd.WriteAt([]byte("x"), 0)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			err = f.commit(ctx)
			if tc == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel: %v", err)
			}
			if tc == "changed bytes" && (err == nil || err.Error() != "E2EE staging file integrity mismatch") {
				t.Fatalf("readback: %v", err)
			}
			want := []byte("old")
			if tc == "unchanged" {
				want = data
			}
			if (err == nil) != (tc == "unchanged") {
				t.Fatalf("unexpected commit result %v", err)
			}
			got, err := dir.ReadFile(f.name)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("wrong destination after commit, err=%v", err)
			}
		})
	}
}

func TestQAStageCreateFailureLeavesNoRecord(t *testing.T) {
	const actor, job = "owner", "0123456789abcdef0123456789abcdef"
	for _, what := range []string{"staging collision", "journal collision", "read only directory"} {
		t.Run(what, func(t *testing.T) {
			dir, journal := t.TempDir(), t.TempDir()
			sourceID, targetID := testE2EEIdentity(t), testE2EEIdentity(t)
			open := func(id TransferIdentity) *E2EETransfers {
				tr, err := NewE2EETransfers(id, DefaultE2EETransferConfig())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(tr.Close)
				return tr
			}
			source, target := open(sourceID), open(targetID)
			if err := target.Recover(journal); err != nil {
				t.Fatal(err)
			}
			src := filepath.Join(dir, "source")
			if err := os.WriteFile(src, []byte("QA"), 0600); err != nil {
				t.Fatal(err)
			}
			fields := func(op, path string, peer map[string]any) map[string]any {
				return map[string]any{"op": op, "path": path, "size": peer["size"],
					"source_device_id": sourceID.DeviceID, "target_device_id": targetID.DeviceID,
					"peer_identity_public_key": peer["identity_public_key"], "peer_ephemeral_public_key": peer["ephemeral_public_key"], "peer_ephemeral_signature": peer["ephemeral_signature"]}
			}
			offer := e2eeCall(t, target, actor, job, fields("offer_e2ee", "", nil))
			opened := e2eeCall(t, source, actor, job, fields("open_source_e2ee", src, offer))
			record := filepath.Join(journal, job)
			prior := filepath.Join(dir, e2eeTempPrefix+job)
			if what == "journal collision" {
				prior = record
			}
			if what == "read only directory" {
				if os.Geteuid() == 0 {
					t.Skip("requires unprivileged UID")
				}
				if err := os.Chmod(dir, 0500); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod(dir, 0700)
			} else if err := os.WriteFile(prior, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := target.Handle(t.Context(), actor, job, fields("open_target_e2ee", filepath.Join(dir, "target"), opened)); err == nil {
				t.Fatal("unexpected staging success")
			}
			e2eeCall(t, target, actor, job, map[string]any{"op": "abort_e2ee"})
			if what != "journal collision" {
				if _, err := os.Lstat(record); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("record leaked: %v", err)
				}
			}
			if what != "read only directory" {
				if got, err := os.ReadFile(prior); err != nil || string(got) != "keep" {
					t.Fatalf("pre-existing file changed: %v", err)
				}
			}
		})
	}
}
