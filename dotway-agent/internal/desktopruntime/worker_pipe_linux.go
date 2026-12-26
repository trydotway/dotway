package desktopruntime

import (
	"os"

	"golang.org/x/sys/unix"
)

func workerFramePipe() (*os.File, *os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	// A smaller buffer is only slower, so an unprivileged limit is accepted.
	if raw, err := r.SyscallConn(); err == nil {
		_ = raw.Control(func(fd uintptr) { _, _ = unix.FcntlInt(fd, unix.F_SETPIPE_SZ, workerPipeBuffer) })
	}
	return r, w, nil
}
