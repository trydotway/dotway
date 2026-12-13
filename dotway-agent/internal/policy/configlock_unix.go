//go:build unix

package policy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// lockConfigFile serializes configuration writers across processes with an
// exclusive flock on a private lock file that is never followed as a symlink.
// The kernel releases the lock if the holder dies.
func lockConfigFile(configPath string) (func(), error) {
	path := configLockPath(configPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open configuration lock: %w", err)
	}
	deadline := time.Now().Add(configLockTimeout)
	for {
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			_ = unix.Close(fd)
			return nil, fmt.Errorf("lock configuration: %w", err)
		}
		if time.Now().After(deadline) {
			_ = unix.Close(fd)
			return nil, errConfigBusy
		}
		time.Sleep(25 * time.Millisecond)
	}
	return func() {
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = unix.Close(fd)
	}, nil
}
