package tools

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/policy"
)

func newCheckpoint(t *testing.T, store checkpointStore, path string) map[string]any {
	t.Helper()
	result, err := store.create(context.Background(), map[string]any{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimPrefix(strings.SplitN(extractText(result), "\n", 2)[0], "checkpoint_id: ")
	if !checkpointIDPattern.MatchString(id) {
		t.Fatalf("invalid checkpoint response: %v", result)
	}
	return map[string]any{"checkpoint_id": id}
}

func writeCheckpointFixture(t *testing.T, path string, contents []byte) {
	t.Helper()
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireCheckpointContents(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%s: got %d bytes, want %d, error=%v", path, len(got), len(want), err)
	}
}

func TestCheckpointPersistentRestore(t *testing.T) {
	ctx := context.Background()
	stateDir := filepath.Join(t.TempDir(), "agent-state")
	path := filepath.Join(t.TempDir(), "binary")
	original := bytes.Repeat([]byte{0xff, 0, 'a', '\n'}, 4096)
	writeCheckpointFixture(t, path, original)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}

	args := newCheckpoint(t, checkpointStore{stateDir: stateDir}, path)
	reopened := checkpointStore{stateDir: stateDir}
	result, err := reopened.inspect(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	var metadata checkpointMeta
	if err := json.Unmarshal([]byte(extractText(result)), &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.ID != args["checkpoint_id"] || metadata.Path != path || metadata.Snapshot == "" ||
		metadata.ExpiresAt.Sub(metadata.CreatedAt) != 168*time.Hour {
		t.Fatalf("unexpected metadata: %+v", metadata)
	}
	archive := filepath.Join(stateDir, "checkpoints", metadata.Snapshot)
	info, err := os.Stat(archive)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("archive permissions: %o", info.Mode().Perm())
	}
	for _, missing := range []bool{false, true} {
		if missing {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		} else {
			writeCheckpointFixture(t, path, []byte("updated"))
		}
		result, err := reopened.restore(ctx, args)
		if err != nil || !strings.HasPrefix(extractText(result), "Restored checkpoint "+metadata.ID) {
			t.Fatalf("restore result: %v, %v", result, err)
		}
		requireCheckpointContents(t, path, original)
		if info, err := os.Stat(path); runtime.GOOS != "windows" && (err != nil || info.Mode().Perm() != 0o640) {
			t.Fatalf("restore did not preserve snapshot permissions: %v, %v", info, err)
		}
	}
	if _, err := (checkpointStore{stateDir: t.TempDir()}).inspect(ctx, args); err == nil {
		t.Fatal("checkpoint crossed identity state directories")
	}
}

func TestCheckpointCorruptPayloadRollsBack(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "source")
	stateDir := filepath.Join(root, "state")
	store := checkpointStore{stateDir: stateDir}
	writeCheckpointFixture(t, path, []byte("stored payload"))
	args := newCheckpoint(t, store, path)
	archive := filepath.Join(stateDir, "checkpoints", args["checkpoint_id"].(string)+".zip")

	file, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	dataOffset, err := file.File[0].DataOffset()
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	damaged, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	damaged[dataOffset] ^= 1
	writeCheckpointFixture(t, archive, damaged)
	current := []byte("keep current bytes")
	writeCheckpointFixture(t, path, current)
	if _, err := store.inspect(ctx, args); err != nil {
		t.Fatalf("metadata inspection should not read payload: %v", err)
	}
	if _, err := store.restore(ctx, args); err == nil || !strings.Contains(err.Error(), "restore failed") {
		t.Fatalf("restore accepted corrupt payload: %v", err)
	}
	requireCheckpointContents(t, path, current)
	requireCheckpointContents(t, archive, damaged)
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 2 {
		t.Fatalf("failed restore leaked a sibling: %v, %v", entries, err)
	}
}

func TestCheckpointInvalidOrForbiddenTarget(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	allowed := filepath.Join(dir, "allowed")
	if err := os.Mkdir(allowed, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "source")
	contents := []byte("unchanged")
	writeCheckpointFixture(t, path, contents)
	store := checkpointStore{stateDir: filepath.Join(dir, "state")}

	for _, hours := range []any{0, 721, 1.5, "60"} {
		if _, err := store.create(ctx, map[string]any{"path": path, "retention_hours": hours}); err == nil {
			t.Fatalf("invalid retention accepted: %v", hours)
		}
	}
	if _, err := store.create(ctx, map[string]any{"path": dir}); err == nil {
		t.Fatal("directory checkpoint accepted")
	}
	if _, err := store.restore(ctx, map[string]any{"checkpoint_id": "../outside"}); err == nil {
		t.Fatal("invalid checkpoint identifier accepted")
	}
	args := newCheckpoint(t, store, path)

	manager, err := policy.Global()
	if err != nil {
		t.Fatal(err)
	}
	original := manager.Config().AllowedDirectories
	t.Cleanup(func() {
		if err := manager.Set("allowedDirectories", original); err != nil {
			t.Error(err)
		}
	})
	if err := manager.Set("allowedDirectories", []string{allowed}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.create(ctx, map[string]any{"path": path}); err == nil {
		t.Fatal("checkpoint created for a forbidden path")
	}
	if _, err := store.inspect(ctx, args); err == nil {
		t.Fatal("metadata disclosed for a forbidden path")
	}
	if _, err := store.restore(ctx, args); err == nil {
		t.Fatal("checkpoint restored to a forbidden path")
	}
	requireCheckpointContents(t, path, contents)
}

func TestCheckpointRejectsUntrustedStorage(t *testing.T) {
	state := t.TempDir()
	outside := t.TempDir()
	path := filepath.Join(outside, "source")
	writeCheckpointFixture(t, path, []byte("checkpoint input"))
	if err := os.Symlink(outside, filepath.Join(state, "checkpoints")); err != nil {
		t.Skipf("OS cannot create symlink fixture: %v", err)
	}
	store := checkpointStore{stateDir: state}
	if _, err := store.create(context.Background(), map[string]any{"path": path}); err == nil {
		t.Fatal("checkpoint written through a storage directory symlink")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected files outside storage: %v, %v", entries, err)
	}
}

func TestCheckpointAtomicCancelBeforeCommit(t *testing.T) {
	dir := t.TempDir()
	name := "original"
	path := filepath.Join(dir, name)
	contents := []byte("keep")
	writeCheckpointFixture(t, path, contents)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err = writeSiblingAtomic(ctx, root, name, 0o600, func(w io.Writer) error {
		_, err := io.WriteString(w, "replacement")
		cancel()
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	requireCheckpointContents(t, path, contents)
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("canceled replacement leaked a sibling: %v, %v", entries, err)
	}
}
