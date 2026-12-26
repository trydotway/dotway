//go:build unix

package cliruntime

import (
	"errors"
	"os/exec"

	"golang.org/x/sys/unix"
)

func tryLock(path string) (func(), error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EINTR) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return func() { _ = unix.Close(fd) }, nil
}

func configureHidden(*exec.Cmd) {}
