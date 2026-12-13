package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Write in the target directory, keeping the original file intact until the
// complete replacement has been checked and synced.
func writeSiblingAtomic(ctx context.Context, root *os.Root, path string, mode os.FileMode, write func(io.Writer) error) error {
	parent, err := root.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer parent.Close()
	return writeInDirectoryAtomic(ctx, parent, filepath.Base(path), mode, write, nil)
}

func writeInDirectoryAtomic(ctx context.Context, parent *os.Root, name string, mode os.FileMode, write func(io.Writer) error, beforeRename func() error) error {
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	temp := ".dotway-" + hex.EncodeToString(nonce[:])
	f, err := parent.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer parent.Remove(temp)

	err = write(f)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			return err
		}
	}
	return parent.Rename(temp, name)
}

// A no-op edit bypasses this helper so it preserves the inode and mtime.
func atomicTextWrite(root *os.Root, path string, write func(io.Writer) error) error {
	mode := os.FileMode(0o644)
	if info, err := root.Stat(path); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("target is not a regular file")
		}
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := root.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeSiblingAtomic(context.Background(), root, path, mode, write)
}
