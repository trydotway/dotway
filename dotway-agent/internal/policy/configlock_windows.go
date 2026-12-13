//go:build windows

package policy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

// lockConfigFile serializes configuration writers across processes with an
// exclusive LockFileEx byte-range lock. Windows releases it if the holder dies.
func lockConfigFile(configPath string) (func(), error) {
	path := configLockPath(configPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("configuration lock is not a regular file")
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open configuration lock: %w", err)
	}
	handle := windows.Handle(f.Fd())
	deadline := time.Now().Add(configLockTimeout)
	for {
		err = windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
		if err == nil {
			break
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			_ = f.Close()
			return nil, fmt.Errorf("lock configuration: %w", err)
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			return nil, errConfigBusy
		}
		time.Sleep(25 * time.Millisecond)
	}
	return func() {
		_ = windows.UnlockFileEx(handle, 0, 1, 0, new(windows.Overlapped))
		_ = f.Close()
	}, nil
}
