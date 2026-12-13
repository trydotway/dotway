package policy

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Verified file handles (T069-05) and directory durability (T069-06).

var (
	errNotRegular        = errors.New("not a regular file")
	errChangedDuringOpen = errors.New("file changed between inspection and open")
	errTooLarge          = errors.New("file exceeds the size limit")
	errConfigBusy        = errors.New("another Dotway process is changing the configuration; try again shortly")
)

// configLockTimeout bounds how long a writer waits for the configuration lock.
var configLockTimeout = 10 * time.Second

// verifiedOpenHook lets tests act between inspection and open.
var verifiedOpenHook func(path string)

// openVerifiedRegular opens path through a handle on its parent directory and
// proves that the opened file is the regular file that was inspected: a name
// replaced by a symlink, another file or a hard link in between is refused.
func openVerifiedRegular(path string) (*os.File, os.FileInfo, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	name := filepath.Base(path)
	before, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, before, errNotRegular
	}
	if verifiedOpenHook != nil {
		verifiedOpenHook(path)
	}
	// Nonblocking, so a concurrent swap to a FIFO cannot stall the open
	// before the handle check below refuses it.
	f, err := root.OpenFile(name, os.O_RDONLY|openNonblock, 0)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("%w: %v", errChangedDuringOpen, err)
	}
	after, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !after.Mode().IsRegular() || !os.SameFile(before, after) {
		f.Close()
		return nil, nil, errChangedDuringOpen
	}
	return f, after, nil
}

// readVerifiedRegular reads at most max bytes from a verified handle; the
// bound applies to the opened file, not to an earlier stat.
func readVerifiedRegular(path string, max int) ([]byte, error) {
	f, _, err := openVerifiedRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > max {
		return nil, errTooLarge
	}
	return raw, nil
}

// errDirSyncUnsupported reports that no directory flush happened because the
// platform cannot flush directory handles (Windows). Callers must not treat
// it as a durable flush, but it is not a write failure either.
var errDirSyncUnsupported = errors.New("directory flush is not supported on this platform")

// syncDir makes a completed rename or create in dir durable. Native rename
// durability on Windows is not verified.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return errDirSyncUnsupported
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// writePrivateTemp stages raw in a new private temporary file in dir.
func writePrivateTemp(dir, pattern string, raw []byte) (string, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	name := f.Name()
	if err = f.Chmod(0o600); err == nil {
		if _, err = f.Write(raw); err == nil {
			err = f.Sync()
		}
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

// configLockPath is the exclusive-lock file beside a config, for example
// config.json -> config.lock. It is created once and never removed.
func configLockPath(configPath string) string {
	return strings.TrimSuffix(configPath, filepath.Ext(configPath)) + ".lock"
}
