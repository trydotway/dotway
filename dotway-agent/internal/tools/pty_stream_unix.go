//go:build !windows

package tools

import (
	ptylib "github.com/aymanbagabas/go-pty"
	"golang.org/x/sys/unix"
	"io"
	"os"
)

// go-pty creates a blocking master. Duplicate it in nonblocking mode before
// os.NewFile so Go registers it with netpoll and Close interrupts blocked I/O.
func newPTYStream(pt ptylib.Pty) (io.ReadWriteCloser, error) {
	fd, err := unix.FcntlInt(pt.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err = unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), "dotway-pty-master"), nil
}
