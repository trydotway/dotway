//go:build linux && !android

package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"syscall"
)

const e2eeStageAccess = os.O_RDWR

// Re-read the same private file descriptor after sync, immediately before
// publication. Equal length and timestamps can hide a second write within
// one filesystem tick. Do not reuse a digest from an earlier sync boundary.
// This checks filesystem-visible bytes, not storage after publication.
func (f *e2eeTransferFile) verifyStaged(ctx context.Context) error {
	before, err := f.file.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm()&0077 != 0 ||
		before.Size() != f.size || before.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("E2EE staging file changed")
	}
	digest := sha256.New()
	buf := make([]byte, min(int64(256<<10), f.size))
	for off := int64(0); off < f.size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		part := buf[:min(int64(len(buf)), f.size-off)]
		if n, err := f.file.ReadAt(part, off); err != nil || n != len(part) {
			return errors.New("E2EE staging file readback failed")
		}
		_, _ = digest.Write(part)
		off += int64(len(part))
	}
	after, err := f.file.Stat()
	if err != nil || after.Mode() != before.Mode() || after.Size() != f.size ||
		after.Sys().(*syscall.Stat_t).Ctim != before.Sys().(*syscall.Stat_t).Ctim ||
		!after.ModTime().Equal(before.ModTime()) || !bytes.Equal(digest.Sum(nil), f.digest.Sum(nil)) {
		return errors.New("E2EE staging file integrity mismatch")
	}
	return ctx.Err()
}
