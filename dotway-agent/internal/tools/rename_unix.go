//go:build !windows

package tools

import (
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
)

// Anchor both parent directories before renameat so independent allowed roots
// retain traversal resistance, including when a parent is concurrently moved.
func renameScoped(sourceRoot *os.Root, source string, destRoot *os.Root, destination string) error {
	from, err := sourceRoot.Open(filepath.Dir(source))
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := destRoot.Open(filepath.Dir(destination))
	if err != nil {
		return err
	}
	defer to.Close()
	return unix.Renameat(int(from.Fd()), filepath.Base(source), int(to.Fd()), filepath.Base(destination))
}
