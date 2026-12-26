//go:build !windows

package tools

import (
	"errors"
	"math"
	"syscall"
)

func availableDiskBytes(path string) (uint64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, err
	}
	if stat.Bsize <= 0 {
		return 0, errors.New("invalid filesystem block size")
	}
	bsize := uint64(stat.Bsize)
	bavail := uint64(stat.Bavail)
	if bavail != 0 && bsize > math.MaxUint64/bavail {
		return 0, errors.New("filesystem free-space value overflow")
	}
	return bavail * bsize, nil
}
